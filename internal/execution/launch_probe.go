package execution

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"shephrd/internal/coord"
	"shephrd/internal/fault"
	"shephrd/internal/proc"
	"shephrd/internal/store"
)

func (x *Executor) setup(ctx context.Context, host Host, a *coord.Attempt, r *coord.Run, command string) error {
	setupErr := host.Call(ctx, "setup", SetupRequest{Path: a.Workspace, Command: command, Log: filepath.Join(r.Dir, "setup.log")}, nil)
	err := x.write(ctx, func(tx *store.Tx) error {
		if setupErr == nil || fault.As(setupErr).Kind == "setup_failed" {
			if err := coord.SetWorkspaceState(tx, "system", a, "held", ""); err != nil {
				return err
			}
		}
		if setupErr == nil {
			return nil
		}
		t, err := coord.Load(tx, r.Task)
		if err != nil {
			return err
		}
		_, err = coord.RevokeLaunch(tx, t, r, "setup_failed")
		return err
	})
	return errors.Join(setupErr, err)
}

func (x *Executor) checkDispatch(ctx context.Context, r *coord.Run) error {
	fresh, err := coord.LoadRun(x.DB, r.ID)
	if err != nil {
		return err
	}
	if fresh.LaunchState == "pending" && fresh.AdmitBy > store.Timestamp(time.Now()) {
		return nil
	}
	if fresh.LaunchState == "pending" {
		if err := x.revokeLaunch(ctx, fresh, "start_failed"); err != nil {
			return err
		}
	}
	return fault.New("stale_run", "run %d is no longer open for dispatch", r.ID)
}

func (x *Executor) revokeLaunch(ctx context.Context, run *coord.Run, reason string) error {
	return x.write(ctx, func(tx *store.Tx) error {
		t, err := coord.Load(tx, run.Task)
		if err != nil {
			return err
		}
		_, err = coord.RevokeLaunch(tx, t, run, reason)
		return err
	})
}

func (x *Executor) saveEndpoint(ctx context.Context, id int64, endpoint string) error {
	return x.write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE runs SET endpoint = ? WHERE id = ? AND endpoint = ''`, endpoint, id)
		return err
	})
}

func (e ExitResponse) Matches(r *coord.Run) bool {
	if !e.Found {
		return false
	}
	if r.LaunchState == "" {
		return e.Record.RunID == 0
	}
	return (r.LaunchState == "admitted" || r.LaunchState == "ready") && r.PID > 0 && r.Start != "" &&
		e.Record.RunID == r.ID && e.Record.SupervisorPID == r.PID && e.Record.SupervisorStartTime == r.Start
}

func (x *Executor) probeLaunch(ctx context.Context, r *coord.Run) (string, error) {
	if r.LaunchState == "pending" {
		return x.probePending(ctx, r)
	}
	host, err := x.Host(r.Host)
	var state StateResponse
	if err != nil || r.PID == 0 || r.Start == "" || host.Call(ctx, "probe", proc.Identity{PID: r.PID, Start: r.Start}, &state) != nil {
		state.State = "unknown"
	}
	var exit ExitResponse
	if state.State == "exited" || (state.State == "live" && r.Endpoint == "") {
		if err := host.Call(ctx, "exit_record", RunDirRequest{RunDir: r.Dir}, &exit); err != nil && state.State == "exited" {
			state.State = "unknown"
			exit = ExitResponse{}
		}
	}
	observed := state.State
	err = x.write(ctx, func(tx *store.Tx) error {
		fresh, err := coord.LoadRun(tx, r.ID)
		if err != nil {
			return err
		}
		defer func() { *r = *fresh }()
		if fresh.Liveness == "exited" {
			observed = "exited"
			return nil
		}
		t, err := coord.Load(tx, fresh.Task)
		if err != nil {
			return err
		}
		if err := recoverEndpoint(tx, fresh, exit.Launch); err != nil {
			return err
		}
		switch observed {
		case "live":
			if err := coord.SetLiveness(tx, fresh, "live"); err != nil {
				return err
			}
			if fresh.LaunchState == "admitted" && fresh.LaunchStateAt <= store.Timestamp(tx.Now.Add(-coord.LaunchGrace)) {
				return holdLaunch(tx, t, "start_not_ready")
			}
			return nil
		case "exited":
			status, session := -1, ""
			reason := "lost"
			if exit.Matches(fresh) {
				status, session = exit.Record.Status, exit.Record.Session
				if fresh.LaunchState == "ready" {
					if exit.Record.PiSettled {
						if _, err := tx.Exec(`UPDATE runs SET pi_settled = 1 WHERE id = ?`, fresh.ID); err != nil {
							return err
						}
					}
					return coord.RecordExit(tx, fresh, status, session)
				}
				reason = "start_failed"
			}
			if fresh.StopReason == "" {
				if _, err := tx.Exec(`UPDATE runs SET stop_reason = ? WHERE id = ?`, reason, fresh.ID); err != nil {
					return err
				}
			} else {
				reason = fresh.StopReason
			}
			if err := coord.RecordExit(tx, fresh, status, session); err != nil {
				return err
			}
			return holdLaunch(tx, t, reason)
		default:
			observed = "unknown"
			return setUnknown(tx, fresh, t, "lost")
		}
	})
	return observed, err
}

func (x *Executor) probePending(ctx context.Context, r *coord.Run) (string, error) {
	var exit ExitResponse
	if r.AdmitBy > store.Timestamp(time.Now()) {
		if host, err := x.Host(r.Host); err == nil {
			_ = host.Call(ctx, "exit_record", RunDirRequest{RunDir: r.Dir}, &exit)
		}
	}
	err := x.write(ctx, func(tx *store.Tx) error {
		fresh, err := coord.LoadRun(tx, r.ID)
		if err != nil {
			return err
		}
		*r = *fresh
		if err := recoverEndpoint(tx, r, exit.Launch); err != nil {
			return err
		}
		if r.LaunchState != "pending" {
			return nil
		}
		openFailed := exit.Launch != nil && exit.Launch.RunID == r.ID && exit.Launch.Phase == "failed" && strings.HasPrefix(exit.Launch.ErrorKind, "open:")
		if !openFailed && r.AdmitBy > store.Timestamp(tx.Now) {
			return nil
		}
		t, err := coord.Load(tx, r.Task)
		if err != nil {
			return err
		}
		_, err = coord.RevokeLaunch(tx, t, r, "start_failed")
		return err
	})
	if err != nil {
		return "", err
	}
	if r.LaunchState == "admitted" || r.LaunchState == "ready" {
		return x.Probe(ctx, r)
	}
	return r.Liveness, nil
}

func recoverEndpoint(tx *store.Tx, r *coord.Run, receipt *LaunchReceipt) error {
	if r.Endpoint != "" || receipt == nil || receipt.RunID != r.ID || receipt.Endpoint == "" {
		return nil
	}
	r.Endpoint = receipt.Endpoint
	_, err := tx.Exec(`UPDATE runs SET endpoint = ? WHERE id = ?`, r.Endpoint, r.ID)
	return err
}

func holdLaunch(tx *store.Tx, t *coord.Task, reason string) error {
	if t.State == "running" || t.State == "waiting" {
		return coord.Hold(tx, t, reason)
	}
	return nil
}
