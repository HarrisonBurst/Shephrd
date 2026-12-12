package cli_test

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"shephrd/internal/testkit"
)

func launchTask(t *testing.T) (*testkit.Env, string) {
	t.Helper()
	env := withHerdr(t)
	env.Script(map[string][][]action{"t_1": {{{"wait": "finish"}}}})
	env.OK("task", "create", "--repo", "api", "--objective", "Work")
	return env, filepath.Join(env.Home, ".local", "share", "shephrd", "runs", "t_1", "1")
}

func launchMarker(t *testing.T, env *testkit.Env, name string) string {
	t.Helper()
	dir := filepath.Join(env.Home, ".fakeherdr")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func launchRun(env *testkit.Env) map[string]any {
	return env.OK("task", "log", "t_1")["run"].(map[string]any)
}

func expireLaunch(t *testing.T, env *testkit.Env, readiness bool) {
	t.Helper()
	run := launchRun(env)
	ageRun(t, env, run)
	if run["launch_state"] == nil {
		return
	}
	column := "admit_by"
	if readiness {
		column = "launch_state_at"
	}
	db, err := sql.Open("sqlite", filepath.Join(env.Home, ".local", "state", "shephrd", "shephrd.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE runs SET `+column+` = '2020-01-01T00:00:00.000000000Z' WHERE id = ?`, run["run"]); err != nil {
		t.Fatal(err)
	}
}

func checkRevoked(t *testing.T, env *testkit.Env) {
	t.Helper()
	run := launchRun(env)
	if run["launch_state"] != "revoked" || run["stop_reason"] != "launch_revoked" || run["liveness"] != "exited" || run["exit_status"] != nil || run["pid"] != nil {
		t.Errorf("expected an unadmitted revocation: %v", run)
	}
	if state := env.Task("t_1")["state"]; state != "held" {
		t.Errorf("expected a held task, got %v", state)
	}
}

func TestLaunchMissingPresentation(t *testing.T) {
	env, dir := launchTask(t)
	launchMarker(t, env, "server-missing")
	env.Refused("start_failed", "task", "start", "t_1")
	checkRevoked(t, env)
	if journal := mustReadIfExists(filepath.Join(dir, "launch.json")); !strings.Contains(journal, `"phase":"failed"`) || !strings.Contains(journal, `"error_kind":"open:plugin_failed"`) {
		t.Errorf("expected the failed open receipt, got %q", journal)
	}
	if len(env.Calls()) != 0 || len(herdrPanes(env)) != 0 {
		t.Fatal("missing presentation launched a fallback")
	}
}

func TestLaunchAcknowledgedWithoutSupervisor(t *testing.T) {
	for _, restart := range []bool{false, true} {
		name := "reconcile"
		if restart {
			name = "daemon_restart"
		}
		t.Run(name, func(t *testing.T) {
			env, dir := launchTask(t)
			marker := launchMarker(t, env, "ack-without-supervisor")
			if restart {
				stop := env.StartDaemon()
				defer stop()
				env.OK("task", "start", "t_1")
				stop()
			} else {
				env.OK("task", "start", "t_1")
			}
			if journal := mustReadIfExists(filepath.Join(dir, "launch.json")); !strings.Contains(journal, `"phase":"send_acked"`) {
				t.Errorf("expected send receipt, got %q", journal)
			}
			expireLaunch(t, env, false)
			if restart {
				env.StartDaemon()
				env.Eventually("the restarted daemon to hold the expired launch", func() bool { return env.Task("t_1")["state"] == "held" })
			} else {
				env.OK("workspace", "reconcile")
			}
			checkRevoked(t, env)
			if panes := herdrPanes(env); len(panes) != 1 || panes[0]["runs"] != float64(1) || len(env.Calls()) != 0 {
				t.Fatalf("unexpected replay or fallback: panes %v, harness %v", panes, env.Calls())
			}
			if t.Failed() {
				return
			}
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
			env.OK("task", "resume", "t_1")
			env.Eventually("explicit resume to launch a second generation", func() bool {
				return launchRun(env)["launch_state"] == "ready" && len(callsFor(env, "t_1", 0)) > 0
			})
			if launchRun(env)["generation"] != float64(2) || len(callsFor(env, "t_1", 0)) != 1 {
				t.Fatalf("resume did not launch exactly once: %v, %v", launchRun(env), env.Calls())
			}
		})
	}
}

func TestLaunchRevocationWins(t *testing.T) {
	env, dir := launchTask(t)
	pause := launchMarker(t, env, "pause-before-run")
	started := make(chan testkit.Result, 1)
	go func() { started <- env.Run("", "task", "start", "t_1") }()
	defer os.Remove(pause)
	env.Eventually("the endpoint to be persisted before dispatch returns", func() bool { return mustReadIfExists(filepath.Join(dir, "endpoint")) != "" })
	callback := *env
	callback.Vars = map[string]string{"SHEPHRD_RUN_TOKEN": mustRead(t, filepath.Join(dir, "token"))}
	callback.Refused("launch_protocol", "_started", "--pid", "1", "--start", "old")
	if stopped := env.Run("", "task", "stop", "t_1"); stopped.Code != 0 {
		t.Errorf("stop before admission: %+v", stopped)
	}
	checkRevoked(t, env)
	if err := os.Remove(pause); err != nil {
		t.Fatal(err)
	}
	<-started
	env.Eventually("the refused supervisor to exit", func() bool { return herdrPanes(env)[0]["closed"] == true })
	if len(env.Calls()) != 0 || mustReadIfExists(filepath.Join(dir, "exit.json")) != "" {
		t.Fatalf("refused supervisor started a harness or wrote exit evidence: %v", env.Calls())
	}
}

func pauseAdmissionReply(t *testing.T, env *testkit.Env) string {
	t.Helper()
	pause := launchMarker(t, env, "pause-admission-reply")
	shim := filepath.Join(env.Home, "callback")
	script := `#!/bin/sh
if [ "$1" = _started ]; then
    reply=$("` + env.Bin + `" "$@") || exit $?
    echo ack >> "` + pause + `.attempts"
    if [ -e "` + pause + `.drop-all" ]; then exit 1; fi
    if [ -e "` + pause + `.drop-once" ]; then
        rm "` + pause + `.drop-once"
        exit 1
    fi
    : > "` + pause + `.committed"
    i=0
    while [ -e "` + pause + `" ] && [ "$i" -lt 400 ]; do
        sleep .025
        i=$((i+1))
    done
    printf '%s\n' "$reply"
else
    exec "` + env.Bin + `" "$@"
fi
`
	if err := os.WriteFile(shim, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	installRelease(t, env, shim)
	t.Cleanup(func() { os.Remove(pause) })
	return pause
}

func TestLaunchAdmissionWins(t *testing.T) {
	env, dir := launchTask(t)
	pause := pauseAdmissionReply(t, env)
	dispatch := launchMarker(t, env, "pause-before-run")
	defer os.Remove(dispatch)
	started := make(chan testkit.Result, 1)
	go func() { started <- env.Run("", "task", "start", "t_1") }()
	env.Eventually("the endpoint to be persisted", func() bool { return mustReadIfExists(filepath.Join(dir, "endpoint")) != "" })
	callback := *env
	callback.Vars = map[string]string{"SHEPHRD_RUN_TOKEN": mustRead(t, filepath.Join(dir, "token"))}
	if err := os.Remove(dispatch); err != nil {
		t.Fatal(err)
	}
	if result := <-started; result.Code != 0 {
		t.Fatalf("start: %+v", result)
	}
	env.Eventually("the supervisor's admission to commit", func() bool { _, err := os.Stat(pause + ".committed"); return err == nil })
	callback.Refused("launch_identity", "_started", "--launch-protocol", "2", "--pid", "1", "--start", "other")
	callback.Refused("launch_identity", "_ready", "--pid", "1", "--start", "other")
	expireLaunch(t, env, false)
	env.OK("workspace", "reconcile")
	if run := launchRun(env); run["launch_state"] != "admitted" || run["liveness"] != "live" || len(env.Calls()) != 0 {
		t.Errorf("expected admission to win before the process is ready: %v", run)
	}
	if err := os.Remove(pause); err != nil {
		t.Fatal(err)
	}
	env.Eventually("the admitted harness to start once", func() bool { return len(callsFor(env, "t_1", 0)) == 1 })
	if !t.Failed() {
		env.Eventually("harness process readiness", func() bool { return launchRun(env)["launch_state"] == "ready" })
	}
}

func TestLaunchAdmittedButNotReady(t *testing.T) {
	env, _ := launchTask(t)
	pause := pauseAdmissionReply(t, env)
	env.OK("task", "start", "t_1")
	env.Eventually("the supervisor's admission to commit", func() bool { _, err := os.Stat(pause + ".committed"); return err == nil })
	expireLaunch(t, env, true)
	env.OK("workspace", "reconcile")
	run, task := launchRun(env), env.Task("t_1")
	if run["launch_state"] != "admitted" || run["liveness"] != "live" || task["state"] != "held" || task["reason"] != "start_not_ready" {
		t.Fatalf("expected an admitted supervisor held without readiness: %v, %v", run, task)
	}
	env.Refused("run_live", "task", "resume", "t_1")
	if len(env.Calls()) != 0 {
		t.Fatal("the harness started while admission reply was paused")
	}
}

func TestLaunchAdmissionReplyLost(t *testing.T) {
	for _, kind := range []string{"drop-once", "drop-all"} {
		t.Run(kind, func(t *testing.T) {
			env, dir := launchTask(t)
			pause := pauseAdmissionReply(t, env)
			if err := os.Remove(pause); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(pause+"."+kind, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			env.OK("task", "start", "t_1")
			if kind == "drop-once" {
				env.Eventually("same identity to recover its admission", func() bool { return len(callsFor(env, "t_1", 0)) == 1 })
				env.Eventually("recovered supervisor to record readiness", func() bool { return launchRun(env)["launch_state"] == "ready" })
			} else {
				env.Eventually("unconfirmed admission to exit", func() bool { return herdrPanes(env)[0]["closed"] == true })
				if len(env.Calls()) != 0 || mustReadIfExists(filepath.Join(dir, "exit.json")) != "" || launchRun(env)["launch_state"] != "admitted" {
					t.Fatal("losing all admission replies spawned a harness, wrote exit evidence, or undid the winning admission")
				}
				env.OK("workspace", "reconcile")
				if state := env.Task("t_1")["state"]; state != "held" {
					t.Fatalf("unconfirmed admission should be held after group exit, got %v", state)
				}
			}
			if attempts := mustRead(t, pause+".attempts"); attempts != "ack\nack\n" {
				t.Fatalf("expected exactly one retry of the committed admission, got %q", attempts)
			}
		})
	}
}

func TestLaunchReadinessRequiresProcessStart(t *testing.T) {
	env, _ := withHarness(t)
	pause := pauseAdmissionReply(t, env)
	env.OK("task", "create", "--repo", "api", "--objective", "Work")
	env.OK("task", "start", "t_1")
	env.Eventually("the headless supervisor to commit admission", func() bool { _, err := os.Stat(pause + ".committed"); return err == nil })
	if err := os.WriteFile(filepath.Join(env.Home, "fakebin", "codex"), []byte("invalid executable"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(pause); err != nil {
		t.Fatal(err)
	}
	run := launchRun(env)
	exitPath := filepath.Join(run["dir"].(string), "exit.json")
	env.Eventually("a bound exit record", func() bool { return mustReadIfExists(exitPath) != "" })
	var exit map[string]any
	if err := json.Unmarshal([]byte(mustRead(t, exitPath)), &exit); err != nil {
		t.Fatal(err)
	}
	if exit["status"] != float64(127) || exit["run_id"] != run["run"] || exit["supervisor_pid"] != run["pid"] || exit["supervisor_start_time"] == nil || exit["supervisor_start_time"] == "" {
		t.Fatalf("unexpected exit from a supervisor whose harness never started: %+v", exit)
	}
	env.StartDaemon()
	if task := waitStateFromDaemon(t, env, "t_1", "held"); task["reason"] != "start_failed" {
		t.Fatalf("expected startup failure: %v", task)
	}
	if run := launchRun(env); run["launch_state"] != "admitted" || run["generation"] != float64(1) || len(env.Calls()) != 0 {
		t.Fatalf("startup failure became ready or replayed: %v", run)
	}
}

func TestLaunchAdmittedHostLoss(t *testing.T) {
	m := threeMachines(t)
	m.laptop.InstallHarnesses()
	m.home.OK("repo", "add", testkit.GitRepo(t, "api"), "--host", "laptop")
	m.home.OK("task", "create", "--repo", "api", "--objective", "Work")
	m.laptop.Script(map[string][][]action{"t_1": {{{"wait": "finish"}}}})
	m.home.OK("task", "start", "t_1")
	m.home.Eventually("remote harness to start", func() bool { return len(callsFor(m.laptop, "t_1", 0)) == 1 })
	m.home.SSHDown("me@laptop", true)
	m.home.OK("workspace", "reconcile")
	if state := m.home.Task("t_1")["state"]; state != "held" {
		t.Errorf("host loss must retain the task and workspace, got %v", state)
	} else {
		m.home.Refused("liveness_unknown", "task", "resume", "t_1")
		m.home.Refused("liveness_unknown", "task", "retry", "t_1")
	}
	m.home.SSHDown("me@laptop", false)
	m.home.OK("workspace", "reconcile")
	if run := launchRun(m.home); run["liveness"] != "live" || run["generation"] != float64(1) {
		t.Fatalf("expected the original supervisor to reconcile once reachable: %v", run)
	}
	m.home.OK("task", "stop", "t_1")
}
