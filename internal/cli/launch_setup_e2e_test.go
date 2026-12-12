package cli_test

import (
	"os"
	"path/filepath"
	"testing"

	"shephrd/internal/testkit"
)

func TestLaunchRevocationDoesNotReleaseAnActiveSetup(t *testing.T) {
	for _, restart := range []bool{false, true} {
		name := "stop"
		if restart {
			name = "deadline_after_restart"
		}
		t.Run(name, func(t *testing.T) {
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
			if restart {
				stop()
				expireLaunch(t, env, false)
				env.StartDaemon()
				env.WaitState("t_1", "held")
			} else {
				env.OK("task", "stop", "t_1")
			}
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
}

func TestLaunchLostSetupReplyRetainsWorkspace(t *testing.T) {
	m := threeMachines(t)
	m.laptop.InstallHarnesses()
	m.home.OK("repo", "add", testkit.GitRepo(t, "api"), "--host", "laptop", "--setup", "echo prepared")
	m.home.OK("task", "create", "--repo", "api", "--objective", "Setup")
	m.home.SSHDropOperation("me@laptop", "setup")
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
}
