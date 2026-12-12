package proc

import (
	"errors"
	"io"
	"os/exec"
	"syscall"
)

type GroupAnchor struct {
	identity Identity
	cmd      *exec.Cmd
	pipe     io.WriteCloser
}

func AnchorGroup() (*GroupAnchor, error) {
	cmd := exec.Command("/bin/sh", "-c", "read -r unused")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		pipe.Close()
		return nil, err
	}
	a := &GroupAnchor{cmd: cmd, pipe: pipe}
	a.identity, err = Of(cmd.Process.Pid)
	if err != nil || !a.identity.OwnsGroup() {
		a.Close()
		return nil, errors.New("cannot verify new setup process group")
	}
	return a, nil
}

func (a *GroupAnchor) Identity() Identity { return a.identity }

func (id Identity) OwnsGroup() bool {
	if id.PID <= 1 || id.Start == "" || id.Probe() != "live" {
		return false
	}
	pgid, err := syscall.Getpgid(id.PID)
	return err == nil && pgid == id.PID
}

func (a *GroupAnchor) Kill() error {
	// This is our unreaped child. Its PID cannot be reassigned between
	// verification and the group signal, even if it exits in the gap.
	if a.cmd == nil || !a.identity.OwnsGroup() {
		return errors.New("setup process group ownership is unproven")
	}
	return syscall.Kill(-a.identity.PID, syscall.SIGKILL)
}

func (a *GroupAnchor) Close() {
	if a.cmd != nil {
		a.pipe.Close()
		a.cmd.Wait()
		a.cmd = nil
	}
}

func GroupAbsent(pgid int) bool {
	return pgid > 1 && errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH)
}
