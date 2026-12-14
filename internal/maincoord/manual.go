package maincoord

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"shephrd/internal/config"
	"shephrd/internal/coordination"
	"shephrd/internal/fault"
	"shephrd/internal/proc"
	"shephrd/internal/store"
)

func (s State) interactiveTable() string {
	if s.manual {
		return "manual_pi"
	}
	return "main_coordinator"
}

func manualState(tx *store.Tx) (State, error) {
	s := State{manual: true}
	err := tx.QueryRow(`SELECT session,turn,pid,started,pi_model,state,kind,interactive_snapshot,ready,item FROM manual_pi WHERE id=1 AND NOT EXISTS(SELECT 1 FROM main_coordinator)`).Scan(&s.Session, &s.Turn, &s.PID, &s.Started, &s.PiModel, &s.State, &s.Kind, &s.Snapshot, &s.Ready, &s.Item)
	if err != nil {
		return State{}, err
	}
	if s.State != "running" || s.Kind != "interactive" || (proc.Identity{PID: s.PID, Start: s.Started}).Probe() != "live" {
		return State{}, coordination.ErrPending
	}
	return s, nil
}

func manualInteractive(ctx context.Context, db *store.Store, cfg *config.Config, getenv config.Getenv, id proc.Identity) (any, error) {
	denied := fault.New("interactive_unavailable", "manual Pi requires exclusive local ownership and no registration")
	if !strings.Contains(cfg.MainPi.Model, "/") {
		return nil, denied
	}
	var s State
	err := db.Write(ctx, func(tx *store.Tx) error {
		var prior proc.Identity
		err := tx.QueryRow("SELECT pid,started FROM manual_pi WHERE id=1").Scan(&prior.PID, &prior.Start)
		if err == nil {
			if prior.Probe() != "exited" || proc.GroupAlive(prior.PID) {
				_, err = tx.Exec("UPDATE manual_pi SET state='invalid',ready=0 WHERE id=1")
				return err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		res, err := tx.Exec(`INSERT OR REPLACE INTO manual_pi(id,session,turn,pid,started,pi_model)
 SELECT 1,?,1,?,?,? WHERE NOT EXISTS(SELECT 1 FROM main_coordinator) AND NOT EXISTS(SELECT 1 FROM surface_inputs WHERE answered=0)`, uuid.NewString(), id.PID, id.Start, cfg.MainPi.Model)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return denied
		}
		s, err = manualState(tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	if !s.manual {
		return nil, denied
	}
	dir := filepath.Join(Dir(cfg), "manual", "work")
	if err = os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	err = runInteractive(ctx, db, cfg, getenv, s, dir)
	if cleanup := os.RemoveAll(dir); cleanup != nil {
		return nil, cleanup
	}
	_, release := db.Exec("DELETE FROM manual_pi WHERE session=?", s.Session)
	if err != nil {
		return nil, err
	}
	return map[string]any{"manual": true}, release
}
