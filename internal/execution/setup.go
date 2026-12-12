package execution

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"shephrd/internal/coord"
	"shephrd/internal/fault"
	"shephrd/internal/store"
)

const setupReservedEvent = "run.setup_reserved"
const setupDispatchEvent = "run.setup_dispatching"

func setupReservation(q coord.Querier, r *coord.Run, a *coord.Attempt) (setupScope, bool, bool, error) {
	scope := scopeForSetup(r, a)
	var reserved, dispatched bool
	err := q.QueryRow(`SELECT token_hash,
		EXISTS(SELECT 1 FROM events WHERE seq > ? AND run = runs.id AND name = ?),
		EXISTS(SELECT 1 FROM events WHERE seq > ? AND run = runs.id AND name = ?)
		FROM runs WHERE id = ?`, r.FromSeq, setupReservedEvent, r.FromSeq, setupDispatchEvent, r.ID).Scan(&scope.Key, &reserved, &dispatched)
	return scope, reserved, dispatched, err
}

func scopeForSetup(r *coord.Run, a *coord.Attempt) setupScope {
	return setupScope{Host: r.Host, Task: r.Task, Attempt: r.Attempt, Run: r.ID, Generation: r.Generation, Workspace: a.Workspace}
}

func (x *Executor) setup(ctx context.Context, host Host, a *coord.Attempt, r *coord.Run, token, command string) error {
	scope := scopeForSetup(r, a)
	scope.Key = coord.TokenHash(token)
	var receipt setupReceipt
	setupErr := host.Call(ctx, "prepare_setup", scope, nil)
	if setupErr == nil {
		setupErr = x.write(ctx, func(tx *store.Tx) error {
			current, err := coord.CurrentRun(tx, &coord.Task{ID: r.Task})
			if err != nil {
				return err
			}
			if current == nil || current.ID != r.ID || current.LaunchState != "pending" || current.AdmitBy <= store.Timestamp(tx.Now) {
				return fault.New("stale_run", "run %d is no longer open for setup dispatch", r.ID)
			}
			_, err = tx.Emit(setupDispatchEvent, "system", r.Task, r.Attempt, r.ID, nil)
			return err
		})
	}
	if setupErr == nil {
		setupErr = host.Call(ctx, "run_setup", setupRequest{Scope: scope, Command: command}, &receipt)
	}
	natural := setupErr == nil && receipt.Scope == scope && receipt.Phase == setupCompleted
	if setupErr == nil {
		switch {
		case natural && receipt.Failure != "":
			setupErr = fault.New("setup_failed", "setup command failed: %s; see %s", receipt.Failure, filepath.Join(r.Dir, "setup.log"))
		case natural:
		case receipt.Scope == scope && receipt.Phase == setupCancelled:
			setupErr = fault.New("setup_cancelled", "setup for run %d was cancelled; workspace retained", r.ID)
		default:
			setupErr = fault.New("setup_unconfirmed", "setup outcome for run %d is unconfirmed; workspace retained", r.ID)
		}
	}
	err := x.write(ctx, func(tx *store.Tx) error {
		t, err := coord.Load(tx, r.Task)
		if err != nil {
			return err
		}
		current, err := coord.CurrentRun(tx, t)
		if err != nil || current == nil || current.ID != r.ID || t.Attempt != r.Attempt {
			return err
		}
		if natural {
			fresh, err := coord.LoadAttempt(tx, r.Task, r.Attempt)
			if err != nil {
				return err
			}
			if fresh.WorkspaceState == "unknown" {
				if err := coord.SetWorkspaceState(tx, "system", fresh, "held", ""); err != nil {
					return err
				}
				a.WorkspaceState = "held"
			}
		}
		if setupErr == nil {
			return nil
		}
		_, err = coord.RevokeLaunch(tx, t, current, "setup_failed")
		return err
	})
	return errors.Join(setupErr, err)
}

func (x *Executor) stopSetup(ctx context.Context, t *coord.Task, r *coord.Run, scope setupScope) error {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var receipt setupReceipt
	host, err := x.Host(r.Host)
	if err == nil && host.Call(ctx, "stop_setup", scope, &receipt) == nil && receipt.Scope == scope &&
		(receipt.Phase == setupCancelled || receipt.Phase == setupCompleted) {
		return nil
	}
	return stopSetupUnconfirmed(t, r)
}

func stopSetupUnconfirmed(t *coord.Task, r *coord.Run) error {
	return fault.New("stop_unconfirmed", "%s run %d launch is revoked, but setup cessation on %s could not be confirmed; workspace retained", t.Ref, r.Generation, r.Host).
		WithNext("task", "stop", t.Ref)
}
