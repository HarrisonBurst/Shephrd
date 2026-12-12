package coord

import (
	"time"

	"shephrd/internal/fault"
	"shephrd/internal/store"
)

const LaunchProtocol = 2

const LaunchGrace = 2 * time.Minute

func BeginLaunch(tx *store.Tx, caller string, t *Task, purpose string, dir func(int64) string) (*Run, string, error) {
	r, token, err := BeginRun(tx, caller, t, purpose, dir)
	if err != nil {
		return nil, "", err
	}
	r.AdmitBy = store.Timestamp(tx.Now.Add(LaunchGrace))
	if _, err := tx.Exec(`UPDATE runs SET admit_by = ? WHERE id = ?`, r.AdmitBy, r.ID); err != nil {
		return nil, "", err
	}
	return r, token, setLaunchState(tx, r, "pending", map[string]any{"admit_by": r.AdmitBy})
}

func setLaunchState(tx *store.Tx, r *Run, state string, data map[string]any) error {
	r.LaunchState, r.LaunchStateAt = state, store.Timestamp(tx.Now)
	if _, err := tx.Exec(`UPDATE runs SET launch_state = ?, launch_state_at = ? WHERE id = ?`, state, r.LaunchStateAt, r.ID); err != nil {
		return err
	}
	if data == nil {
		data = make(map[string]any)
	}
	data["run"], data["at"] = r.Generation, r.LaunchStateAt
	_, err := tx.Emit("run.launch_"+state, "system", r.Task, r.Attempt, r.ID, data)
	return err
}

func AdmitLaunch(tx *store.Tx, r *Run, protocol, pid int, start string) error {
	if protocol != LaunchProtocol || pid < 1 || start == "" {
		return fault.New("launch_protocol", "run %d requires a protocol %d supervisor identity", r.ID, LaunchProtocol)
	}
	if r.StopReason != "" {
		return fault.New("run_stopped", "run %d was stopped before admission was confirmed", r.ID)
	}
	if r.LaunchState == "admitted" || r.LaunchState == "ready" {
		if r.PID == pid && r.Start == start {
			return nil
		}
		return fault.New("launch_identity", "run %d was admitted for another supervisor", r.ID)
	}
	if r.LaunchState != "pending" || r.Liveness != "starting" || r.AdmitBy <= store.Timestamp(tx.Now) {
		return fault.New("launch_expired", "run %d is no longer open to admission", r.ID)
	}
	a, err := LoadAttempt(tx, r.Task, r.Attempt)
	if err != nil {
		return err
	}
	if err := MarkLive(tx, r, pid, start, "", a.Harness, a.Model); err != nil {
		return err
	}
	return setLaunchState(tx, r, "admitted", nil)
}

func ReadyLaunch(tx *store.Tx, r *Run, pid int, start, session string) error {
	if (r.LaunchState != "admitted" && r.LaunchState != "ready") || r.PID != pid || r.Start != start {
		return fault.New("launch_identity", "run %d does not admit this supervisor", r.ID)
	}
	if r.LaunchState == "ready" {
		return nil
	}
	if session != "" {
		if _, err := tx.Exec(`UPDATE attempts SET session = ? WHERE task = ? AND n = ?`, session, r.Task, r.Attempt); err != nil {
			return err
		}
	}
	return setLaunchState(tx, r, "ready", nil)
}

func RevokeLaunch(tx *store.Tx, t *Task, r *Run, reason string) (bool, error) {
	if r.LaunchState != "pending" {
		return false, nil
	}
	now := store.Timestamp(tx.Now)
	result, err := tx.Exec(`UPDATE runs SET stop_reason = 'launch_revoked', liveness = 'exited', exited_at = ?, exit_status = NULL
		WHERE id = ? AND launch_state = 'pending' AND id = (SELECT run FROM tasks WHERE id = ?)`, now, r.ID, t.ID)
	if err != nil {
		return false, err
	}
	if n, err := result.RowsAffected(); n != 1 || err != nil {
		return false, err
	}
	r.StopReason, r.Liveness, r.Exited, r.ExitStatus = "launch_revoked", "exited", now, nil
	if err := setLaunchState(tx, r, "revoked", map[string]any{"reason": reason}); err != nil {
		return false, err
	}
	return true, Hold(tx, t, reason)
}
