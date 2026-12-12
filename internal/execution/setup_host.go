package execution

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"shephrd/internal/coord"
	"shephrd/internal/fault"
	"shephrd/internal/proc"
)

const (
	setupPrepared    = "prepared"
	setupRunning     = "running"
	setupStopping    = "stopping"
	setupCancelled   = "cancelled"
	setupCompleted   = "completed"
	setupUnconfirmed = "unconfirmed"
)

type setupScope struct {
	Host       string `json:"host"`
	Task       int64  `json:"task"`
	Attempt    int64  `json:"attempt"`
	Run        int64  `json:"run"`
	Generation int64  `json:"generation"`
	Workspace  string `json:"workspace"`
	Key        string `json:"key"`
}

type setupRequest struct {
	Scope   setupScope `json:"scope"`
	Command string     `json:"command"`
}

type setupReceipt struct {
	Scope   setupScope    `json:"scope"`
	Phase   string        `json:"phase"`
	Group   proc.Identity `json:"group"`
	Failure string        `json:"failure,omitempty"`
}

func (s setupScope) dir(env HostEnv) (string, error) {
	if s.Host != env.Host || s.Task < 1 || s.Attempt < 1 || s.Run < 1 || s.Generation < 1 || !filepath.IsAbs(s.Workspace) || len(s.Key) != 64 {
		return "", fault.New("setup_identity", "setup reservation does not identify this host and run")
	}
	return filepath.Join(env.DataDir, "runs", coord.TaskRef(s.Task), strconv.FormatInt(s.Generation, 10)), nil
}

func withSetupLock(ctx context.Context, dir string, fn func() error) error {
	lock, err := os.OpenFile(filepath.Join(dir, "setup.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	for ctx.Err() == nil {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return fn()
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return err
		}
		select {
		case <-ctx.Done():
		case <-time.After(25 * time.Millisecond):
		}
	}
	return ctx.Err()
}

func readSetupReceipt(dir string, scope setupScope) (setupReceipt, error) {
	var receipt setupReceipt
	body, err := os.ReadFile(filepath.Join(dir, "setup.json"))
	if err != nil {
		return receipt, err
	}
	if err := json.Unmarshal(body, &receipt); err != nil {
		return receipt, err
	}
	if receipt.Scope != scope {
		return receipt, fault.New("setup_identity", "setup receipt does not match this reservation")
	}
	return receipt, nil
}

func (r setupReceipt) save(dir, phase string) error {
	r.Phase = phase
	if err := writeRunJSON(filepath.Join(dir, "setup.json"), r); err != nil {
		return err
	}
	return syncSetupDir(dir)
}

func syncSetupDir(dir string) error {
	file, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer file.Close()
	return file.Sync()
}

func prepareSetup(ctx context.Context, env HostEnv, scope setupScope) error {
	dir, err := scope.dir(env)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return withSetupLock(ctx, dir, func() error {
		if _, err := readSetupReceipt(dir, scope); !errors.Is(err, os.ErrNotExist) {
			return fault.New("setup_identity", "setup receipt already exists or cannot be read")
		}
		if err := (setupReceipt{Scope: scope}).save(dir, setupPrepared); err != nil {
			return err
		}
		for parent := filepath.Dir(dir); ; parent = filepath.Dir(parent) {
			if err := syncSetupDir(parent); err != nil {
				return err
			}
			if parent == filepath.Clean(env.DataDir) {
				return nil
			}
		}
	})
}

func runSetup(env HostEnv, req setupRequest) (setupReceipt, error) {
	dir, err := req.Scope.dir(env)
	if err != nil {
		return setupReceipt{}, err
	}
	var owner setupReceipt
	var anchor *proc.GroupAnchor
	var cmd *exec.Cmd
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	logPath := filepath.Join(dir, "setup.log")
	err = withSetupLock(ctx, dir, func() error {
		var err error
		owner, err = readSetupReceipt(dir, req.Scope)
		if err != nil || owner.Phase == setupCancelled {
			return err
		}
		if owner.Phase != setupPrepared || owner.Group != (proc.Identity{}) {
			return fault.New("setup_identity", "setup has already been dispatched")
		}
		log, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		defer log.Close()
		anchor, err = proc.AnchorGroup()
		if err != nil {
			return err
		}
		owner.Group = anchor.Identity()
		if err := owner.save(dir, setupRunning); err != nil {
			return err
		}
		cmd = exec.CommandContext(ctx, "/bin/sh", "-c", req.Command)
		cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = req.Scope.Workspace, []string{"PATH=" + env.Path, "HOME=" + env.Home}, log, log
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: owner.Group.PID}
		if err := cmd.Start(); err != nil {
			anchor.Close()
			owner.Phase, owner.Failure = setupCompleted, err.Error()
			return owner.save(dir, owner.Phase)
		}
		owner.Phase = setupRunning
		return nil
	})
	if anchor != nil {
		defer anchor.Close()
	}
	if err != nil || owner.Phase != setupRunning {
		return owner, err
	}

	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	var waitErr error
	done := false
	for {
		select {
		case waitErr = <-wait:
			done = true
		case <-tick.C:
		}
		cancelled := false
		err := withSetupLock(context.Background(), dir, func() error {
			current, err := readSetupReceipt(dir, req.Scope)
			if err != nil || current.Group != owner.Group {
				return fault.New("setup_identity", "setup group's recorded identity is unproven")
			}
			switch current.Phase {
			case setupStopping:
				if err := anchor.Kill(); err != nil {
					return err
				}
				cancelled = true
				return nil
			case setupRunning:
				if !done {
					return nil
				}
				anchor.Close()
				if ctx.Err() != nil || !cmd.ProcessState.Exited() || !proc.GroupAbsent(owner.Group.PID) {
					owner.Phase = setupUnconfirmed
				} else {
					owner.Phase = setupCompleted
					if waitErr != nil {
						owner.Failure = waitErr.Error()
					}
				}
				return owner.save(dir, owner.Phase)
			default:
				return fault.New("setup_identity", "setup receipt changed unexpectedly")
			}
		})
		if err != nil {
			if !done {
				<-wait
			}
			return setupReceipt{}, err
		}
		if !cancelled {
			if done {
				return owner, nil
			}
			continue
		}
		if !done {
			<-wait
		}
		anchor.Close()
		owner.Phase = setupUnconfirmed
		deadline := time.Now().Add(3 * time.Second)
		for {
			if proc.GroupAbsent(owner.Group.PID) {
				owner.Phase = setupCancelled
				break
			}
			if time.Now().After(deadline) {
				break
			}
			<-tick.C
		}
		return owner, withSetupLock(context.Background(), dir, func() error {
			current, err := readSetupReceipt(dir, req.Scope)
			if err != nil || current.Group != owner.Group || current.Phase != setupStopping {
				return fault.New("setup_identity", "cannot record cessation for a different setup group")
			}
			return owner.save(dir, owner.Phase)
		})
	}
}

func stopSetupOnHost(ctx context.Context, env HostEnv, scope setupScope) (setupReceipt, error) {
	dir, err := scope.dir(env)
	if err != nil {
		return setupReceipt{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		var receipt setupReceipt
		err := withSetupLock(ctx, dir, func() error {
			var err error
			receipt, err = readSetupReceipt(dir, scope)
			if err != nil {
				return err
			}
			switch receipt.Phase {
			case setupPrepared:
				if receipt.Group != (proc.Identity{}) {
					return fault.New("setup_identity", "prepared setup has an unexpected group")
				}
				receipt.Phase = setupCancelled
				return receipt.save(dir, receipt.Phase)
			case setupRunning:
				if !receipt.Group.OwnsGroup() {
					return fault.New("setup_identity", "setup group's recorded identity is unproven")
				}
				receipt.Phase = setupStopping
				return receipt.save(dir, receipt.Phase)
			case setupStopping:
				return nil
			case setupCancelled, setupCompleted:
				return syncSetupDir(dir)
			default:
				return fault.New("setup_unconfirmed", "no durable setup cessation receipt")
			}
		})
		if err != nil || receipt.Phase != setupStopping {
			return receipt, err
		}
		select {
		case <-ctx.Done():
			return setupReceipt{}, ctx.Err()
		case <-tick.C:
		}
	}
}
