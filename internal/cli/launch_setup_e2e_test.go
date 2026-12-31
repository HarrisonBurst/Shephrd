package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"shephrd/internal/proc"
	"shephrd/internal/testkit"
)

func TestLaunchRevocationDoesNotReleaseAnActiveSetup(t *testing.T) {
	t.Run("deadline_after_restart", func(t *testing.T) {
		env := initialized(t)
		env.InstallHarnesses()
		env.AppendConfig("[defaults]\nharness = \"codex\"")
		entered := filepath.Join(env.Home, "setup-entered")
		release := filepath.Join(env.Home, "setup-release")
		script := `: > "` + entered + `"; i=0; while [ ! -f "` + release + `" ] && [ "$i" -lt 400 ]; do sleep .025; i=$((i+1)); done`
		env.OK("repo", "add", testkit.GitRepo(t, "api"), "--setup", script)
		env.OK("task", "create", "--repo", "api", "--objective", "Setup")
		env.Script(map[string][][]action{"t_1": {{{"wait": "finish"}}}})
		stop := env.StartDaemon()
		started := make(chan testkit.Result, 1)
		go func() { started <- env.Run("", "task", "start", "t_1") }()
		defer func() { _ = os.WriteFile(release, nil, 0o600) }()
		env.Eventually("setup entered", func() bool { _, err := os.Stat(entered); return err == nil })
		stop()
		expireLaunch(t, env, false)
		env.StartDaemon()
		env.WaitState("t_1", "held")
		checkRevoked(t, env)
		result := env.Run("", "task", "resume", "t_1")
		if result.Code == 0 {
			t.Errorf("resume reused the workspace while setup was active: %v", result)
		}
		if err := os.WriteFile(release, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		<-started
		if t.Failed() {
			return
		}
		if len(env.Calls()) != 0 || mustReadIfExists(filepath.Join(launchRun(env)["dir"].(string), "launch.json")) != "" {
			t.Fatal("the revoked launch must not dispatch after setup returns")
		}
		env.OK("task", "resume", "t_1")
		env.Eventually("fresh generation after setup settles", func() bool { return launchRun(env)["launch_state"] == "ready" })
	})
}

func TestExplicitStopCancelsBlockedSetup(t *testing.T) {
	env := initialized(t)
	env.InstallHarnesses()
	env.AppendConfig("[defaults]\nharness = \"codex\"")
	entered := filepath.Join(env.Home, "setup-entered")
	release := filepath.Join(env.Home, "setup-release")
	script := `echo partial > setup-trace
		/bin/sh -c 'trap "" TERM; i=0; while [ ! -f "$1" ] && [ "$i" -lt 400 ]; do sleep .025; i=$((i+1)); done' child "` + release + `" &
		echo "$$ $!" > "` + entered + `"
		wait
		echo finished >> setup-trace`
	env.OK("repo", "add", testkit.GitRepo(t, "api"), "--setup", script)
	env.OK("task", "create", "--repo", "api", "--objective", "Setup")
	env.StartDaemon()
	started := make(chan testkit.Result, 1)
	go func() { started <- env.Run("", "task", "start", "t_1") }()
	defer func() { _ = os.WriteFile(release, nil, 0o600) }()
	ids := setupFixtureIdentities(t, env, entered)
	env.OK("task", "stop", "t_1")
	for _, id := range ids {
		if id.Probe() != "exited" {
			t.Fatalf("task stop succeeded but blocked setup process %+v survived", id)
		}
	}
	finishSetupStart(t, started, "setup_cancelled")
	checkRevoked(t, env)
	env.Refused("workspace_unavailable", "task", "resume", "t_1")
	trace := filepath.Join(env.Home, ".local", "share", "shephrd", "workspaces", "api", "t_1-1", "setup-trace")
	if got := mustReadIfExists(trace); got != "partial\n" {
		t.Fatalf("partial workspace should be retained unchanged: %q", got)
	}
	if len(env.Calls()) != 0 {
		t.Fatal("cancelled setup started a harness")
	}
}

func TestLaunchLostSetupReplyRetainsWorkspace(t *testing.T) {
	m := threeMachines(t)
	m.laptop.InstallHarnesses()
	m.home.OK("repo", "add", testkit.GitRepo(t, "api"), "--host", "laptop", "--setup", "echo prepared")
	m.home.OK("task", "create", "--repo", "api", "--objective", "Setup")
	m.home.SSHDropOperation("me@laptop", "run_setup")
	m.home.Refused("host_unreachable", "task", "start", "t_1")
	checkRevoked(t, m.home)
	m.home.OK("workspace", "reconcile")
	m.home.Refused("workspace_unavailable", "task", "resume", "t_1")
	retried := m.home.OK("task", "retry", "t_1")
	if attempt := retried["attempt"].(map[string]any); attempt["attempt"] != float64(2) || attempt["workspace_state"] != "held" {
		t.Fatalf("retry did not allocate a new workspace: %v", attempt)
	}
	original := filepath.Join(m.laptop.Home, ".local", "share", "shephrd", "workspaces", "api", "t_1-1")
	if _, err := os.Stat(original); err != nil {
		t.Fatalf("old workspace was not retained: %v", err)
	}
	m.home.WaitState("t_1", "done")
}

const setupLaptop = "me@laptop"

func remoteSetup(t *testing.T, command string) *machines {
	t.Helper()
	m := threeMachines(t)
	m.laptop.InstallHarnesses()
	m.home.OK("repo", "add", testkit.GitRepo(t, "api"), "--host", "laptop", "--setup", command)
	m.home.OK("task", "create", "--repo", "api", "--objective", "Setup")
	return m
}

func startSetup(env *testkit.Env) <-chan testkit.Result {
	started := make(chan testkit.Result, 1)
	go func() { started <- env.Run("", "task", "start", "t_1") }()
	return started
}

func finishSetupStart(t *testing.T, started <-chan testkit.Result, kind string) {
	t.Helper()
	select {
	case r := <-started:
		if r.Code == 0 || !strings.Contains(r.Stderr, kind) {
			t.Fatalf("expected %s after setup stopped, got %+v", kind, r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("start did not return after setup settled")
	}
}

func setupFixtureIdentities(t *testing.T, env *testkit.Env, path string) []proc.Identity {
	t.Helper()
	var ids []proc.Identity
	env.Eventually("setup hook's fixture processes", func() bool {
		fields := strings.Fields(mustReadIfExists(path))
		if len(fields) != 2 {
			return false
		}
		ids = nil
		for _, field := range fields {
			pid, err := strconv.Atoi(field)
			if err != nil || pid < 2 {
				return false
			}
			id, err := proc.Of(pid)
			if err != nil {
				return false
			}
			ids = append(ids, id)
		}
		return true
	})
	return ids
}

func blockedRemoteSetup(t *testing.T) (*machines, <-chan testkit.Result, []proc.Identity, func()) {
	t.Helper()
	dir := t.TempDir()
	entered, release := filepath.Join(dir, "entered"), filepath.Join(dir, "release")
	m := remoteSetup(t, `echo "$$ $PPID" > "`+entered+`"; i=0; while [ ! -f "`+release+`" ] && [ "$i" -lt 800 ]; do sleep .025; i=$((i+1)); done`)
	unblock := func() { _ = os.WriteFile(release, nil, 0o600) }
	t.Cleanup(unblock)
	started := startSetup(m.home)
	return m, started, setupFixtureIdentities(t, m.home, entered), unblock
}

func TestExplicitStopRacesSetupDispatch(t *testing.T) {
	for op, failure := range map[string]string{"prepare_setup": "stale_run", "run_setup": "setup_cancelled"} {
		t.Run(op, func(t *testing.T) {
			entered := filepath.Join(t.TempDir(), "entered")
			m := remoteSetup(t, `echo started >> "`+entered+`"`)
			wait, release := m.home.SSHPauseOperation(setupLaptop, "before", op)
			started := startSetup(m.home)
			wait()
			m.home.OK("task", "stop", "t_1")
			release()
			finishSetupStart(t, started, failure)
			checkRevoked(t, m.home)
			m.home.Refused("workspace_unavailable", "task", "resume", "t_1")
			if _, err := os.Stat(entered); !os.IsNotExist(err) || len(m.laptop.Calls()) != 0 {
				t.Fatal("late setup dispatch did not respect stop")
			}
		})
	}
}

func TestExplicitStopRacesNaturalSetupCompletion(t *testing.T) {
	trace := filepath.Join(t.TempDir(), "trace")
	m := remoteSetup(t, `echo finished >> "`+trace+`"`)
	wait, release := m.home.SSHPauseOperation(setupLaptop, "after", "run_setup")
	started := startSetup(m.home)
	wait()
	m.home.OK("task", "stop", "t_1")
	m.home.Refused("workspace_unavailable", "task", "resume", "t_1")
	release()
	finishSetupStart(t, started, "stale_run")
	checkRevoked(t, m.home)
	m.laptop.Script(map[string][][]action{"t_1": {{{"wait": "finish"}}}})
	m.home.OK("task", "resume", "t_1")
	m.home.Eventually("one replacement harness on resume", func() bool { return len(m.laptop.Calls()) == 1 })
	if got := mustReadIfExists(trace); got != "finished\n" {
		t.Fatalf("natural setup completion was replayed: %q", got)
	}
}

func TestExplicitStopSetupHostOrReplyLoss(t *testing.T) {
	for _, loss := range []string{"offline", "lost_reply", "owner_restart"} {
		t.Run(loss, func(t *testing.T) {
			m, started, ids, unblock := blockedRemoteSetup(t)
			hook, owner := ids[0], ids[1]
			switch loss {
			case "offline":
				m.home.SSHDown(setupLaptop, true)
			case "lost_reply":
				m.home.SSHDropOperation(setupLaptop, "stop_setup")
			case "owner_restart":
				if owner.Probe() != "live" {
					t.Fatal("fixture owner unexpectedly exited")
				}
				if err := syscall.Kill(owner.PID, syscall.SIGKILL); err != nil {
					t.Fatal(err)
				}
				finishSetupStart(t, started, "host_unreachable")
			}
			m.home.Refused("stop_unconfirmed", "task", "stop", "t_1")
			if loss != "lost_reply" && hook.Probe() != "live" {
				t.Fatal("setup should not have been signalled")
			}
			m.home.SSHDown(setupLaptop, false)
			checkRevoked(t, m.home)
			m.home.Refused("workspace_unavailable", "task", "resume", "t_1")
			if loss == "owner_restart" {
				m.home.Refused("stop_unconfirmed", "task", "stop", "t_1")
				if hook.Probe() != "live" {
					t.Fatal("replacement agent signalled the orphaned hook")
				}
				unblock()
				m.home.Eventually("orphan fixture completed naturally", func() bool { return hook.Probe() == "exited" })
				return
			}
			m.home.OK("task", "stop", "t_1")
			finishSetupStart(t, started, "setup_cancelled")
			if hook.Probe() != "exited" {
				t.Fatal("durably cancelled hook survived")
			}
			m.home.Refused("workspace_unavailable", "task", "resume", "t_1")
		})
	}
}

func TestExplicitStopRejectsStaleSetupIdentity(t *testing.T) {
	m, started, ids, unblock := blockedRemoteSetup(t)
	path := filepath.Join(launchRun(m.home)["dir"].(string), "setup.json")
	var receipt map[string]any
	if err := json.Unmarshal([]byte(mustReadIfExists(path)), &receipt); err != nil {
		t.Fatal(err)
	}
	group := receipt["group"].(map[string]any)
	group["start"] = "stale"
	body, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	tmp := path + ".fixture"
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	m.home.Refused("stop_unconfirmed", "task", "stop", "t_1")
	if ids[0].Probe() != "live" {
		t.Fatal("stop signalled a process with stale identity")
	}
	unblock()
	finishSetupStart(t, started, "setup_identity")
	checkRevoked(t, m.home)
	m.home.Refused("workspace_unavailable", "task", "resume", "t_1")
}
