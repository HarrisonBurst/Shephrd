// Command fakessh stands in for ssh in tests. Each simulated machine has
// its own HOME; $HOME/.fakessh/targets.json maps an SSH target to the
// forced command its authorized_keys would run and the HOME of the machine
// it reaches. A file in $HOME/.fakessh/down/<target> makes the target
// unreachable; one in $HOME/.fakessh/drop/<target> runs the command and
// then drops the connection once.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type target struct {
	Command []string `json:"command"`
	Home    string   `json:"home"`
}

func main() {
	args := os.Args[1:]
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		if args[0] == "-o" {
			args = args[1:]
		}
		args = args[1:]
	}
	if len(args) == 0 {
		fail("usage: ssh target command")
	}
	name, command := args[0], strings.Join(args[1:], " ")
	dir := filepath.Join(os.Getenv("HOME"), ".fakessh")
	if _, err := os.Stat(filepath.Join(dir, "down", name)); err == nil {
		fail("ssh: connect to host " + name + ": Connection refused")
	}
	var targets map[string]target
	body, _ := os.ReadFile(filepath.Join(dir, "targets.json"))
	json.Unmarshal(body, &targets)
	t, ok := targets[name]
	if !ok {
		fail("ssh: Could not resolve hostname " + name)
	}
	cmd := exec.Command(t.Command[0], t.Command[1:]...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.Home, "SSH_ORIGINAL_COMMAND=" + command}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	var header struct {
		Op string `json:"op"`
	}
	json.Unmarshal([]byte(command), &header)
	waitPaused(dir, name, "before", header.Op)
	err := cmd.Run()
	waitPaused(dir, name, "after", header.Op)
	drop := filepath.Join(dir, "drop", name)
	if wanted, statErr := os.ReadFile(drop); statErr == nil {
		if len(wanted) == 0 || header.Op == string(wanted) {
			os.Remove(drop)
			fail("Connection to " + name + " closed by remote host.")
		}
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		os.Exit(exit.ExitCode())
	}
	if err != nil {
		fail(err.Error())
	}
}

func waitPaused(dir, target, phase, op string) {
	if op == "" {
		return
	}
	path := filepath.Join(dir, "pause", target+"-"+phase+"-"+op)
	if _, err := os.Stat(path); err != nil {
		return
	}
	if err := os.WriteFile(path+".entered", nil, 0o600); err != nil {
		fail(err.Error())
	}
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return
		}
	}
	fail("timed out at " + phase + " " + op)
}

func fail(message string) {
	fmt.Fprintln(os.Stderr, message)
	os.Exit(255)
}
