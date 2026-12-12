package execution

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestSupervisorRecordsExitWhenStartRegistrationFails(t *testing.T) {
	dir := t.TempDir()
	shephrd := filepath.Join(dir, "shephrd")
	if err := os.WriteFile(shephrd, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	spec := RunSpec{Shephrd: shephrd, Path: os.Getenv("PATH"), Home: dir, Config: filepath.Join(dir, "config"), Command: []string{"true"}, Workspace: dir}
	body, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "run.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHEPHRD_RUN_TOKEN", "token")
	if status := Supervise(dir); status == 0 {
		t.Fatal("supervisor succeeded after start registration failed")
	}
	if _, ok := ReadExit(dir); !ok {
		t.Fatal("supervisor did not write an exit record")
	}
}

func TestSupervisorDoesNotRecordExitForMalformedRun(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "run.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if status := Supervise(dir); status == 0 {
		t.Fatal("supervisor succeeded after malformed run")
	}
	if _, ok := ReadExit(dir); ok {
		t.Fatal("supervisor wrote an exit record without establishing the launch protocol")
	}
}

func TestTurnStatusRetriesTransientError(t *testing.T) {
	dir := t.TempDir()
	count := filepath.Join(dir, "count")
	shephrd := filepath.Join(dir, "shephrd")
	script := "#!/bin/sh\ncount=0\nif [ -f \"$SHEPHRD_TEST_COUNT\" ]; then count=$(cat \"$SHEPHRD_TEST_COUNT\"); fi\ncount=$((count + 1))\nprintf '%s' \"$count\" > \"$SHEPHRD_TEST_COUNT\"\nif [ \"$count\" = 1 ]; then exit 1; fi\nprintf '{\"ended\":true}\\n'\n"
	if err := os.WriteFile(shephrd, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	spec := RunSpec{Shephrd: shephrd, Path: os.Getenv("PATH"), Home: dir, Config: filepath.Join(dir, "config"), Account: []string{"SHEPHRD_TEST_COUNT=" + count}}
	ended, err := spec.turnEnded("token")
	if err != nil || !ended {
		t.Fatalf("turn status: ended=%v err=%v", ended, err)
	}
	body, err := os.ReadFile(count)
	if err != nil {
		t.Fatal(err)
	}
	calls, err := strconv.Atoi(string(body))
	if err != nil || calls != 2 {
		t.Fatalf("turn calls: %q, %v", body, err)
	}
}

// A terminal that starts its shell under login leaves the supervisor in a
// process group of its own that is not the terminal's foreground group.
func TestInteractiveSupervisorTakesTerminalForeground(t *testing.T) {
	if dir := os.Getenv("SHEPHRD_TEST_SUPERVISE"); dir != "" {
		os.Exit(Supervise(dir))
	}
	dir := t.TempDir()
	shephrd := filepath.Join(dir, "shephrd")
	if err := os.WriteFile(shephrd, []byte("#!/bin/sh\nprintf '{\"ended\":true}\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	groups := filepath.Join(dir, "groups")
	spec := RunSpec{Shephrd: shephrd, Path: os.Getenv("PATH"), Home: dir, Config: filepath.Join(dir, "config"), Command: []string{"sh", "-c", "ps -o pgid= -o tpgid= -p $$ > " + groups}, Workspace: dir, Interactive: true}
	body, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "run.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	name, err := ptySlave(master)
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(name, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", `"$0" -test.run='^TestInteractiveSupervisorTakesTerminalForeground$'; true`, os.Args[0])
	cmd.Env = append(os.Environ(), "SHEPHRD_TEST_SUPERVISE="+dir, "SHEPHRD_RUN_TOKEN=token")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	go io.Copy(io.Discard, master)
	err = cmd.Run()
	slave.Close()
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(groups)
	if err != nil {
		t.Fatal(err)
	}
	if ids := strings.Fields(string(out)); len(ids) != 2 || ids[0] != ids[1] {
		t.Fatalf("harness process group and terminal foreground group: %q", out)
	}
}
