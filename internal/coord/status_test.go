package coord

import (
	"testing"

	"shephrd/internal/store"
)

func TestTaskStatuses(t *testing.T) {
	f := newFixture(t)
	driver := f.must(f.create(main, NewTask{Role: "driver", Repo: "api", Objective: "Delegate"}))
	worker := f.must(f.create(main, NewTask{Repo: "web", Objective: "Work"}))
	dir := func(int64) string { return "/run" }
	err := f.write(func(tx *store.Tx) error {
		check := func(d, w TaskStatus) {
			t.Helper()
			got, err := TaskStatuses(tx, driver.ID, worker.ID, -1)
			if err != nil || len(got) != 2 || got[driver.ID] != d || got[worker.ID] != w {
				t.Fatalf("got %v, %v; want driver %v worker %v", got, err, d, w)
			}
		}
		queued := TaskStatus{"queued", "idle"}
		check(queued, queued)
		for _, task := range []*Task{driver, worker} {
			a, err := AllocateAttempt(tx, task, task.Target, func(int64) (string, string) { return "/w", "b" }, 0)
			if err != nil {
				return err
			}
			if err := AdoptAttempt(tx, "system", task, a); err != nil {
				return err
			}
		}
		first, _, err := BeginRun(tx, "system", driver, "start", dir)
		if err != nil {
			return err
		}
		check(TaskStatus{"open", "starting"}, queued)
		if err := RecordExit(tx, first, 0, ""); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE tasks SET wake_at = ? WHERE id = ?`, first.Exited, driver.ID); err != nil {
			return err
		}
		idle := TaskStatus{"open", "idle"}
		r, _, err := BeginLaunch(tx, "system", worker, "start", dir)
		if err != nil {
			return err
		}
		check(idle, TaskStatus{"open", "starting"})
		if err := AdmitLaunch(tx, r, LaunchProtocol, 42, "start"); err != nil {
			return err
		}
		check(idle, TaskStatus{"open", "starting"})
		if err := ReadyLaunch(tx, r, 42, "start", ""); err != nil {
			return err
		}
		live := TaskStatus{"open", "running"}
		check(idle, live)
		if _, _, err := BeginLaunch(tx, "system", driver, "continue", dir); err != nil {
			return err
		}
		for _, id := range []any{first.ID, nil, r.ID} {
			if _, err := tx.Exec(`UPDATE tasks SET run = ? WHERE id = ?`, id, driver.ID); err != nil {
				return err
			}
			check(TaskStatus{"open", "unknown"}, live)
		}
		for _, state := range []string{"waiting", "held", "done", "closed"} {
			if _, err := tx.Exec(`UPDATE tasks SET state = ? WHERE id = ?`, state, worker.ID); err != nil {
				return err
			}
			check(TaskStatus{"open", "unknown"}, TaskStatus{state, "running"})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestExecutionState(t *testing.T) {
	for _, tc := range []struct {
		run  Run
		want string
	}{
		{Run{Liveness: "live", PID: 1, Start: "s"}, "unknown"},
		{Run{Liveness: "live", LaunchState: "ready"}, "unknown"},
		{Run{Liveness: "live", LaunchState: "pending", PID: 1, Start: "s"}, "unknown"},
		{Run{Liveness: "live", LaunchState: "ready", PID: 1, Start: "s", StopReason: "stop"}, "stopping"},
		{Run{Liveness: "starting", StopReason: "stop"}, "stopping"},
		{Run{Liveness: "unknown", StopReason: "stop"}, "unknown"},
		{Run{Liveness: "live", LaunchState: "ready", PID: 1, Start: "s", Exited: "now"}, "unknown"},
		{Run{Liveness: "exited"}, "unknown"},
		{Run{Liveness: "exited", Exited: "now", StopReason: "stop"}, "idle"},
		{Run{Liveness: "exited", Exited: "now", LaunchState: "revoked", StopReason: "launch_revoked"}, "idle"},
	} {
		tc.run.Attempt = 1
		if got := executionState(1, true, &tc.run, false); got != tc.want {
			t.Errorf("%+v: got %s, want %s", tc.run, got, tc.want)
		}
	}
	if got := executionState(2, true, &Run{Attempt: 1, Liveness: "starting"}, false); got != "unknown" {
		t.Errorf("previous attempt: %s", got)
	}
}
