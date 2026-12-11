// Command fakerex stands in for rex in tests. State lives in
// $HOME/.fakerex/state.json; `send-key enter` starts the typed command the
// way a shell's exec would, detached, and the block closes when it exits.
// A `host_id` file there replaces the server's identity and a `down` file
// makes the server unreachable.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"shephrd/internal/proc"
)

const address = "unix:///fake/rex.sock"

type session struct {
	ID    string `json:"session_id"`
	Label string `json:"label"`
}

type block struct {
	ID      string `json:"block_id"`
	Session string `json:"session_id"`
	Label   string `json:"label"`
	Cwd     string `json:"cwd"`
	Typed   string `json:"typed"`
	Command string `json:"command"`
	PID     int    `json:"pid"`
	Start   string `json:"start"`
	Runs    int    `json:"runs"`
	Closed  bool   `json:"closed"`
	Focused bool   `json:"focused"`
}

type state struct {
	Sessions []session `json:"sessions"`
	Blocks   []block   `json:"blocks"`
}

var dir = filepath.Join(os.Getenv("HOME"), ".fakerex")

func main() {
	args := os.Args[1:]
	server := ""
	for len(args) > 0 && strings.HasPrefix(args[0], "--") {
		if args[0] == "--server" {
			server, args = args[1], args[1:]
		}
		args = args[1:]
	}
	if _, err := os.Stat(filepath.Join(dir, "down")); err == nil || (server != "" && server != address) {
		fail(4, "no Rex server is running, and autostart is disabled")
	}
	st := load()
	find := func(id string) *block {
		for i := range st.Blocks {
			if st.Blocks[i].ID == id && !st.Blocks[i].Closed {
				return &st.Blocks[i]
			}
		}
		fail(3, fmt.Sprintf("block target %q not found: session scope: no open block has ID %q", id, id))
		return nil
	}
	flag := func(name string) string {
		if i := slices.Index(args, name); i >= 0 {
			return args[i+1]
		}
		return ""
	}
	switch args[0] {
	case "whoami":
		host := "h1"
		if body, err := os.ReadFile(filepath.Join(dir, "host_id")); err == nil {
			host = strings.TrimSpace(string(body))
		}
		fmt.Printf(`{"endpoint":%q,"host_id":%q}`+"\n", address, host)
	case "ls":
		body, _ := json.Marshal(map[string]any{"sessions": st.Sessions})
		fmt.Println(string(body))
	case "new":
		id := "session:" + strconv.Itoa(len(st.Sessions)+1)
		st.Sessions = append(st.Sessions, session{ID: id, Label: args[1]})
		save(st)
		fmt.Printf(`{"session_id":%q}`+"\n", id)
	case "window":
		id := "block:" + strconv.Itoa(len(st.Blocks)+1)
		st.Blocks = append(st.Blocks, block{ID: id, Session: flag("-s"), Label: args[4], Cwd: flag("-c")})
		save(st)
		fmt.Printf(`{"window_id":"window:%d","block_ids":[%q]}`+"\n", len(st.Blocks), id)
	case "send":
		b := find(flag("-b"))
		b.Typed += args[len(args)-1]
		save(st)
	case "send-key":
		b := find(flag("-b"))
		start(b)
		save(st)
	case "block":
		b := find(args[len(args)-2])
		fmt.Printf(`{"session_id":%q,"block":{"block_id":%q}}`+"\n", b.Session, b.ID)
	case "focus":
		b := find(args[len(args)-1])
		b.Focused = true
		save(st)
	default:
		fail(2, "unsupported "+strings.Join(args, " "))
	}
}

func start(b *block) {
	cmd := exec.Command("sh", "-c", b.Typed)
	cmd.Dir = b.Cwd
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	log, _ := os.OpenFile(filepath.Join(dir, b.ID[len("block:"):]+".log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	cmd.Stdout, cmd.Stderr = log, log
	input := filepath.Join(dir, b.ID[len("block:"):]+".stdin")
	if err := syscall.Mkfifo(input, 0o600); err != nil && !os.IsExist(err) {
		fail(1, err.Error())
	}
	stdin, err := os.OpenFile(input, os.O_RDWR, 0o600)
	if err != nil {
		fail(1, err.Error())
	}
	cmd.Stdin = stdin
	if err := cmd.Start(); err != nil {
		fail(1, err.Error())
	}
	b.PID, b.Command, b.Typed = cmd.Process.Pid, b.Typed, ""
	if id, err := proc.Of(b.PID); err == nil {
		b.Start = id.Start
	}
	b.Runs++
}

func fail(code int, message string) {
	fmt.Fprintln(os.Stderr, "Error: "+message)
	os.Exit(code)
}

func load() state {
	var st state
	body, _ := os.ReadFile(filepath.Join(dir, "state.json"))
	json.Unmarshal(body, &st)
	changed := false
	for i := range st.Blocks {
		b := &st.Blocks[i]
		if !b.Closed && b.PID != 0 && b.Start != "" && (proc.Identity{PID: b.PID, Start: b.Start}).Probe() == "exited" {
			b.Closed = true
			changed = true
		}
	}
	if changed {
		save(st)
	}
	return st
}

func save(st state) {
	os.MkdirAll(dir, 0o700)
	body, _ := json.Marshal(st)
	os.WriteFile(filepath.Join(dir, "state.json"), body, 0o600)
}
