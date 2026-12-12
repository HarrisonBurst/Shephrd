package cli_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"shephrd/internal/testkit"
)

func preAdmissionBinary(t *testing.T) string {
	t.Helper()
	const base = "fc7a5396d80fad12257d8cd88532e18cea4a2a4e"
	check := exec.Command("git", "cat-file", "-e", base+"^{commit}")
	if err := check.Run(); err != nil {
		t.Skip("pre-admission release commit unavailable in this checkout")
	}
	archive := exec.Command("git", "archive", base)
	archive.Dir = filepath.Join("..", "..")
	body, err := archive.Output()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	unpack := exec.Command("tar", "-xf", "-")
	unpack.Dir, unpack.Stdin = dir, bytes.NewReader(body)
	if out, err := unpack.CombinedOutput(); err != nil {
		t.Fatalf("unpack legacy release: %v\n%s", err, out)
	}
	bin := filepath.Join(t.TempDir(), "shephrd")
	build := exec.Command("go", "build", "-ldflags=-X shephrd/internal/version.Release=pre-admission", "-o", bin, "./cmd/shephrd")
	build.Dir = dir
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build legacy release: %v\n%s", err, out)
	}
	return bin
}

func TestLaunchUpgradeLegacySupervisors(t *testing.T) {
	legacy := preAdmissionBinary(t)
	for _, delayed := range []bool{false, true} {
		name := "already_registered"
		if delayed {
			name = "delayed_old_launch"
		}
		t.Run(name, func(t *testing.T) {
			env := testkit.NewEnv(t)
			current := env.Bin
			installRelease(t, env, legacy)
			env.Bin = legacy
			env.OK("init", "--host", "m4")
			env.SetCLIPath()
			env.InstallHarnesses()
			env.AppendConfig("[defaults]\nharness = \"codex\"")
			installHerdr(t, env)
			env.OK("repo", "add", testkit.GitRepo(t, "api"))
			env.OK("task", "create", "--repo", "api", "--objective", "Work")
			runDir := filepath.Join(env.Home, ".local", "share", "shephrd", "runs", "t_1", "1")
			env.Script(map[string][][]action{"t_1": {{{"wait": "upgrade"}, {"work": "Finished"}, {"report": []string{"result", "completed"}}}}})
			var pause string
			if delayed {
				pause = launchMarker(t, env, "pause-before-run")
				defer os.Remove(pause)
			}
			started := make(chan testkit.Result, 1)
			go func() { started <- env.Run("", "task", "start", "t_1") }()
			env.Eventually("legacy endpoint persisted", func() bool { return mustReadIfExists(filepath.Join(runDir, "endpoint")) != "" })
			if !delayed {
				if result := <-started; result.Code != 0 {
					t.Fatalf("legacy start: %+v", result)
				}
				env.Eventually("legacy supervisor registered", func() bool { return launchRun(env)["liveness"] == "live" })
			} else if run := launchRun(env); run["liveness"] != "starting" || run["pid"] != nil {
				t.Fatalf("old launch was not delayed: %v", run)
			}
			oldSchema := migrationVersion(t, env)
			installRelease(t, env, current)
			if delayed {
				probe := *env
				probe.Bin = current
				probe.OK("task", "show", "t_1")
			} else {
				env.Bin = current
				env.OK("task", "show", "t_1")
			}
			if newSchema := migrationVersion(t, env); newSchema <= oldSchema {
				t.Errorf("actual store migration did not occur: %d -> %d", oldSchema, newSchema)
			}
			if delayed {
				if err := os.Remove(pause); err != nil {
					t.Fatal(err)
				}
				<-started
				env.Bin = current
			}
			env.Eventually("the pinned legacy supervisor to be live", func() bool { return launchRun(env)["liveness"] == "live" && len(callsFor(env, "t_1", 0)) == 1 })
			if run, panes := launchRun(env), herdrPanes(env); run["launch_state"] != nil || !strings.Contains(panes[0]["command"].(string), legacy) {
				t.Fatalf("not a legacy launch: %v, %v", run, panes)
			}
			env.StartDaemon()
			if err := os.WriteFile(filepath.Join(env.Home, ".fakeharness", "upgrade"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			waitStateFromDaemon(t, env, "t_1", "done")
			if len(commandErrors(env, "t_1")) != 0 || len(callsFor(env, "t_1", 1)) != 0 || mustReadIfExists(filepath.Join(runDir, "exit.json")) == "" {
				t.Fatalf("legacy launch did not finish cleanly: %v", env.Calls())
			}
		})
	}
}
