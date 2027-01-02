package cli_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"shephrd/internal/execution"
	"shephrd/internal/fault"
	"shephrd/internal/testkit"
)

func TestDirtyWorktreeRelease(t *testing.T) {
	for _, name := range []string{"README.md", "scratch", "nested/.git/private"} {
		t.Run(name, func(t *testing.T) {
			repo := testkit.GitRepo(t, "api")
			base := testkit.Git(t, repo, "rev-parse", "HEAD")
			ws := filepath.Join(filepath.Dir(repo), "worktree")
			testkit.Git(t, repo, "worktree", "add", "-qb", "work", ws, base)
			path := filepath.Join(ws, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			writeReleaseFile(t, ws, name, "keep me")
			err := execution.ReleaseWorkspace(execution.RemoveRequest{Repo: repo, Path: ws, Branch: "work", Base: base})
			if err == nil || fault.As(err).Kind != "workspace_dirty" || mustRead(t, path) != "keep me" {
				t.Fatalf("expected dirty worktree to be retained: %v", err)
			}
		})
	}
}

func TestRecordedSquashWorkspaceRelease(t *testing.T) {
	for _, change := range []string{"clean", "ignored", "private commit"} {
		t.Run(change, func(t *testing.T) {
			f := withGitHub(t, "external", "squash")
			writeReleaseFile(t, f.clone, ".gitignore", "private.env\n")
			testkit.Git(t, f.clone, "add", ".gitignore")
			testkit.Git(t, f.clone, "commit", "-qm", "Ignore local settings")
			testkit.Git(t, f.clone, "push", "origin", "main")
			workspace := f.startSquashForRelease(t)
			switch change {
			case "ignored":
				writeReleaseFile(t, workspace, "private.env", "keep me")
			case "private commit":
				testkit.Git(t, workspace, "commit", "--allow-empty", "-qm", "Local only, same tree")
			}
			head := testkit.Git(t, workspace, "rev-parse", "HEAD")
			out := f.OK("task", "verify", "t_1")
			if out["task"].(map[string]any)["reason"] != "accepted" {
				t.Fatalf("exact squash proof failed: %v", out)
			}
			if got := testkit.Git(t, f.clone, "rev-parse", "refs/heads/shephrd/t_1/1"); got != head {
				t.Fatalf("verification changed the local branch: %s != %s", got, head)
			}
			if change == "clean" {
				if _, err := os.Lstat(workspace); !os.IsNotExist(err) || len(out["released"].([]any)) != 1 {
					t.Fatalf("clean squash workspace not released: %v, %v", out, err)
				}
			} else if _, err := os.Lstat(workspace); err != nil || len(out["retained"].([]any)) != 1 {
				t.Fatalf("unsafe squash workspace not retained: %v, %v", out, err)
			}
		})
	}
}

func TestSlowRemoteWorkspaceReleaseDoesNotBlockWrites(t *testing.T) {
	for _, operation := range []string{"accept", "discard"} {
		t.Run(operation, func(t *testing.T) {
			m := threeMachines(t)
			repo := testkit.GitRepo(t, "api")
			m.home.AppendConfig("[repos.api.landing]\nmode = \"direct\"")
			m.home.OK("repo", "add", repo, "--host", "laptop")
			state, op := "done", "release_workspace"
			args := []string{"task", operation, "t_1"}
			if operation == "discard" {
				state, op = "held", "remove_workspace"
				args = append(args, "--attempt", "1")
				m.laptop.Script(map[string][][]action{"t_1": {{{"report": []string{"blocker", "Stuck"}}}}})
			}
			m.home.OK("task", "create", "--repo", "api", "--objective", "Work")
			workspace := m.home.OK("task", "start", "t_1")["attempt"].(map[string]any)["workspace"].(string)
			m.home.WaitState("t_1", state)
			gate := t.TempDir()
			agent := filepath.Join(gate, "slow-agent")
			fixtureFile(t, agent, `#!/bin/sh
case "$SSH_ORIGINAL_COMMAND" in
  *'"op":"`+op+`"'*)
    touch '`+gate+`/entered'
    i=0
    while [ ! -e '`+gate+`/proceed' ] && [ "$i" -lt 10 ]; do
      sleep 1
      i=$((i + 1))
    done;;
esac
exec '`+m.laptop.Bin+`' agent
`, 0o700)
			m.home.InstallSSH(map[string]testkit.SSHTarget{"me@laptop": {Command: []string{agent}, Home: m.laptop.Home}})
			if operation == "discard" {
				m.home.SSHDropOperation("me@laptop", op)
			}
			released := make(chan testkit.Result, 1)
			go func() { released <- m.home.Run("", args...) }()
			m.home.Eventually("the host's removal operation to block", func() bool {
				_, err := os.Stat(filepath.Join(gate, "entered"))
				return err == nil
			})
			created := m.home.Run("", "task", "create", "--repo", "api", "--objective", "Unrelated write")
			var resumed testkit.Result
			if operation == "discard" && created.Code == 0 {
				resumed = m.home.Run("", "task", "resume", "t_1")
			}
			fixtureFile(t, filepath.Join(gate, "proceed"), "", 0o600)
			out := <-released
			if created.Code != 0 {
				t.Fatalf("slow removal blocked an unrelated write: %+v", created)
			}
			if operation == "discard" {
				resumed.Refusal(t, "workspace_unavailable")
				if out.Code != 0 || !slices.Equal(toStrings(out.JSON(t)["retained"]), []string{workspace}) {
					t.Fatalf("discard without a reply was not retained: %+v", out)
				}
				if _, err := os.Lstat(workspace); !os.IsNotExist(err) {
					t.Fatalf("fixture did not perform the authorized discard: %v", err)
				}
				m.home.Refused("workspace_unavailable", "task", "resume", "t_1")
				out = m.home.Run("", args...)
			}
			if out.Code != 0 || !slices.Equal(toStrings(out.JSON(t)["released"]), []string{workspace}) {
				t.Fatalf("removal did not finish: %+v", out)
			}
		})
	}
}

func TestReleaseRetainsUncertainLifecycleAndForeignWorktree(t *testing.T) {
	for _, change := range []string{"live", "unknown", "unknown workspace", "foreign worktree", "stale registration"} {
		t.Run(change, func(t *testing.T) {
			f := withGitHub(t, "external", "squash")
			workspace := f.startSquashForRelease(t)
			db := f.database(t)
			var err error
			want := "workspace_mismatch"
			switch change {
			case "unknown workspace":
				_, err = db.Exec(`UPDATE attempts SET workspace_state = 'unknown'`)
				want = "workspace_uncertain"
			case "live", "unknown":
				_, err = db.Exec(`UPDATE runs SET liveness = ?`, change)
				want = "run_live"
			case "foreign worktree", "stale registration":
				if err := os.Rename(workspace, workspace+".original"); err != nil {
					t.Fatal(err)
				}
				if change == "foreign worktree" {
					testkit.Git(t, f.clone, "init", "-q", "-b", "foreign", workspace)
					writeReleaseFile(t, workspace, "private", "retain")
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			out := f.OK("task", "verify", "t_1")
			if got := toStrings(out["retained"]); !slices.Equal(got, []string{workspace}) {
				t.Fatalf("unsafe workspace not retained: %v", out)
			}
			if got := releaseReasons(f.Env); !slices.Equal(got, []string{want}) {
				t.Fatalf("retention reason not recorded: %v", got)
			}
			if change == "foreign worktree" {
				if body, err := os.ReadFile(filepath.Join(workspace, "private")); err != nil || string(body) != "retain" {
					t.Fatalf("foreign workspace changed: %q, %v", body, err)
				}
			}
		})
	}
}

func TestReleaseRetainsRevokedLaunchDuringSetup(t *testing.T) {
	t.Run("deadline", func(t *testing.T) { testReleaseRetainsRevokedLaunchDuringSetup(t, false) })
	t.Run("explicit_stop", func(t *testing.T) { testReleaseRetainsRevokedLaunchDuringSetup(t, true) })
}

func testReleaseRetainsRevokedLaunchDuringSetup(t *testing.T, explicitStop bool) {
	t.Helper()
	env := initialized(t)
	env.InstallHarnesses()
	env.AppendConfig("[defaults]\nharness = \"codex\"")
	gate := t.TempDir()
	entered := filepath.Join(gate, "entered")
	proceed := filepath.Join(gate, "proceed")
	script := `pwd > "` + entered + `"; i=0; while [ ! -f "` + proceed + `" ] && [ "$i" -lt 400 ]; do sleep .025; i=$((i+1)); done`
	env.OK("repo", "add", testkit.GitRepo(t, "api"), "--setup", script)
	env.OK("task", "create", "--repo", "api", "--objective", "Work")
	started := make(chan testkit.Result, 1)
	go func() { started <- env.Run("", "task", "start", "t_1") }()
	defer func() { _ = os.WriteFile(proceed, nil, 0o600) }()
	var workspace string
	env.Eventually("setup to enter the workspace", func() bool {
		body, err := os.ReadFile(entered)
		workspace = strings.TrimSpace(string(body))
		return err == nil && len(body) > 0 && body[len(body)-1] == '\n'
	})
	if explicitStop {
		env.OK("task", "stop", "t_1")
		(<-started).Refusal(t, "setup_cancelled")
	} else {
		expireLaunch(t, env, false)
		env.OK("workspace", "reconcile")
	}
	checkRevoked(t, env)
	for _, args := range [][]string{{"task", "discard", "t_1", "--attempt", "1"}, {"task", "discard", "t_1"}} {
		out := env.OK(args...)
		if len(toStrings(out["released"])) != 0 || !slices.Equal(toStrings(out["retained"]), []string{workspace}) {
			t.Fatalf("discard removed a workspace without natural setup completion: %v", out)
		}
	}
	env.OK("workspace", "reconcile")
	if _, err := os.Lstat(workspace); err != nil {
		t.Fatalf("reconcile removed a workspace without natural setup completion: %v", err)
	}
	if got := releaseReasons(env); !slices.Equal(got, []string{"workspace_uncertain"}) {
		t.Fatalf("setup retention reason: %v", got)
	}
	if explicitStop {
		return
	}
	fixtureFile(t, proceed, "", 0o600)
	(<-started).Refusal(t, "stale_run")
	env.OK("workspace", "reconcile")
	if _, err := os.Lstat(workspace); !os.IsNotExist(err) {
		t.Fatalf("clean workspace not released after setup was confirmed: %v", err)
	}
}

func TestReleaseRetriesAfterCloseAndRemediation(t *testing.T) {
	f := withGitHub(t, "external", "squash")
	workspace := f.startSquashForRelease(t)
	db := f.database(t)
	if _, err := db.Exec(`UPDATE runs SET liveness = 'unknown'`); err != nil {
		t.Fatal(err)
	}
	writeReleaseFile(t, workspace, "private", "save this")
	f.OK("task", "verify", "t_1")
	if got := releaseReasons(f.Env); !slices.Equal(got, []string{"run_live"}) {
		t.Fatalf("close did not hold for exit: %v", got)
	}
	if _, err := db.Exec(`UPDATE runs SET liveness = 'exited'`); err != nil {
		t.Fatal(err)
	}
	stop := f.StartDaemon()
	f.Eventually("the restarted daemon to retry release with no new run exit", func() bool {
		return slices.Equal(releaseReasons(f.Env), []string{"run_live", "workspace_dirty"})
	})
	stop()
	f.OK("workspace", "reconcile")
	f.OK("workspace", "reconcile")
	if got := releaseReasons(f.Env); !slices.Equal(got, []string{"run_live", "workspace_dirty"}) {
		t.Fatalf("retry duplicated notification: %v", got)
	}
	f.OK("task", "create", "--repo", "api", "--objective", "Second task with pending release")
	second := f.OK("task", "start", "t_2")["attempt"].(map[string]any)["workspace"].(string)
	f.WaitState("t_2", "done")
	f.OK("task", "accept", "t_2")
	f.gh(t, "pr", "merge", "2", "--repo", f.origin, "--squash")
	if _, err := db.Exec(`UPDATE runs SET liveness = 'unknown' WHERE task = 2`); err != nil {
		t.Fatal(err)
	}
	f.OK("task", "verify", "t_2")
	if _, err := db.Exec(`UPDATE runs SET liveness = 'exited' WHERE task = 2`); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(workspace, "private"), filepath.Join(f.Home, "saved")); err != nil {
		t.Fatal(err)
	}
	stop = f.StartDaemon()
	f.Eventually("the daemon to release the second attempt after run exit", func() bool {
		_, err := os.Lstat(second)
		return os.IsNotExist(err)
	})
	stop()
	if _, err := os.Lstat(workspace); err != nil {
		t.Fatalf("daemon retried already-known dirt: %v", err)
	}
	f.OK("workspace", "reconcile")
	f.OK("workspace", "reconcile")
	if _, err := os.Lstat(workspace); !os.IsNotExist(err) {
		t.Fatalf("safe retry did not release: %v", err)
	}
	if body, err := os.ReadFile(filepath.Join(f.Home, "saved")); err != nil || string(body) != "save this" {
		t.Fatalf("remediation file changed: %q, %v", body, err)
	}
}

func TestReleaseReconcilesInterruptedRemoval(t *testing.T) {
	f := withGitHub(t, "external", "squash")
	workspace := f.startSquashForRelease(t)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	fixtureFile(t, filepath.Join(bin, "git"), `#!/bin/sh
if [ "$3" = worktree ] && [ "$4" = remove ]; then
  '`+git+`' "$@" || exit $?
  kill -KILL "$PPID"
  exit 1
fi
exec '`+git+`' "$@"
`, 0o700)
	f.Path = append([]string{bin}, f.Path...)
	out := f.Run("", "task", "verify", "t_1")
	if out.Code == 0 || f.Task("t_1")["state"] != "closed" {
		t.Fatalf("fixture did not interrupt removal bookkeeping after close: %+v", out)
	}
	if _, err := os.Lstat(workspace); !os.IsNotExist(err) {
		t.Fatalf("fixture did not remove the worktree: %v", err)
	}
	f.Path = f.Path[1:]
	db := f.database(t)
	f.StartDaemon()
	f.Eventually("the daemon to record the already completed removal", func() bool {
		var state string
		return db.QueryRow(`SELECT workspace_state FROM attempts`).Scan(&state) == nil && state == "released"
	})
	testkit.Git(t, f.clone, "rev-parse", "--verify", "refs/heads/shephrd/t_1/1")
}

func TestReleaseRetainsUnsealedOlderAttempt(t *testing.T) {
	env, _ := withLanding(t, "fast-forward")
	env.Script(map[string][][]action{"t_1": {
		{{"work": "keep the old attempt"}, {"report": []string{"blocker", "Stuck"}}},
		{{"work": "a different change"}, {"report": []string{"result", "Done"}}},
	}})
	env.OK("task", "create", "--repo", "api", "--objective", "Fix it")
	old := env.OK("task", "start", "t_1")["attempt"].(map[string]any)["workspace"].(string)
	env.WaitState("t_1", "held")
	current := env.OK("task", "retry", "t_1")["attempt"].(map[string]any)["workspace"].(string)
	env.WaitState("t_1", "done")
	out := env.OK("task", "accept", "t_1")
	if !slices.Equal(toStrings(out["retained"]), []string{old}) || !slices.Equal(toStrings(out["released"]), []string{current}) {
		t.Fatalf("release confused the attempts: %v", out)
	}
	if got := releaseReasons(env); !slices.Equal(got, []string{"workspace_unproved"}) {
		t.Fatalf("older attempt reason: %v", got)
	}
}

func TestDiscardAttemptDoesNotDiscardOtherAttempts(t *testing.T) {
	env, _ := withLanding(t, "fast-forward")
	env.Script(map[string][][]action{"t_1": {
		{{"write": map[string]string{"old": "discard me"}}, {"report": []string{"blocker", "Stuck"}}},
		{{"write": map[string]string{"current": "keep me"}}, {"report": []string{"blocker", "Still stuck"}}},
	}})
	env.OK("task", "create", "--repo", "api", "--objective", "Fix it")
	old := env.OK("task", "start", "t_1")["attempt"].(map[string]any)["workspace"].(string)
	env.WaitState("t_1", "held")
	current := env.OK("task", "retry", "t_1")["attempt"].(map[string]any)["workspace"].(string)
	env.WaitState("t_1", "held")
	out := env.OK("task", "discard", "t_1", "--attempt", "1")
	if !slices.Equal(toStrings(out["released"]), []string{old}) || out["task"].(map[string]any)["state"] != "held" {
		t.Fatalf("attempt discard: %v", out)
	}
	if body, err := os.ReadFile(filepath.Join(current, "current")); err != nil || string(body) != "keep me" {
		t.Fatalf("discard touched another attempt: %q, %v", body, err)
	}
}

func TestReleaseRetainsChangedReport(t *testing.T) {
	env, _ := withHarness(t)
	env.OK("task", "create", "--repo", "api", "--objective", "Research", "--deliverable", "report")
	workspace := env.OK("task", "start", "t_1")["attempt"].(map[string]any)["workspace"].(string)
	env.WaitState("t_1", "done")
	writeReleaseFile(t, workspace, "report.md", "Unsnapshotted findings")
	out := env.OK("task", "accept", "t_1")
	if !slices.Equal(toStrings(out["retained"]), []string{workspace}) {
		t.Fatalf("changed report was not retained: %v", out)
	}
	if body, err := os.ReadFile(filepath.Join(workspace, "report.md")); err != nil || string(body) != "Unsnapshotted findings" {
		t.Fatalf("report changed: %q, %v", body, err)
	}
}

func TestReleaseRetainsReportWhenWorktreeLinkDisagrees(t *testing.T) {
	env, repo := withHarness(t)
	env.OK("task", "create", "--repo", "api", "--objective", "Research", "--deliverable", "report")
	workspace := env.OK("task", "start", "t_1")["attempt"].(map[string]any)["workspace"].(string)
	env.WaitState("t_1", "done")
	other := filepath.Join(t.TempDir(), "other")
	testkit.Git(t, repo, "worktree", "add", "--force", other, "shephrd/t_1/1")
	writeReleaseFile(t, workspace, ".git", mustRead(t, filepath.Join(other, ".git")))
	out := env.OK("task", "accept", "t_1")
	if !slices.Equal(toStrings(out["retained"]), []string{workspace}) || !slices.Equal(releaseReasons(env), []string{"workspace_mismatch"}) {
		t.Errorf("mismatched worktree not retained with an identity reason: %v", out)
	}
	if body := mustRead(t, filepath.Join(workspace, "report.md")); body != "# Findings\n" {
		t.Fatalf("report changed: %q", body)
	}
}

func (f *forgeEnv) startSquashForRelease(t *testing.T) string {
	t.Helper()
	f.OK("task", "create", "--repo", "api", "--objective", "Fix it")
	workspace := f.OK("task", "start", "t_1")["attempt"].(map[string]any)["workspace"].(string)
	f.WaitState("t_1", "done")
	f.OK("task", "accept", "t_1")
	f.gh(t, "pr", "merge", "1", "--repo", f.origin, "--squash")
	return workspace
}

func releaseReasons(env *testkit.Env) []string {
	var kinds []string
	for _, event := range env.OK("task", "show", "t_1", "--events", "200")["events"].([]any) {
		e := event.(map[string]any)
		if e["name"] == "workspace.retained" {
			kinds = append(kinds, e["data"].(map[string]any)["kind"].(string))
		}
	}
	return kinds
}

func writeReleaseFile(t *testing.T, workspace, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(workspace, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
