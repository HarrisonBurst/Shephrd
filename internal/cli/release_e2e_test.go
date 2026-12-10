package cli_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"shephrd/internal/testkit"
)

func TestRecordedSquashWorkspaceRelease(t *testing.T) {
	for _, change := range []string{"clean", "tracked", "untracked", "ignored", "private commit", "nested metadata"} {
		t.Run(change, func(t *testing.T) {
			f := withGitHub(t, "external", "squash")
			writeReleaseFile(t, f.clone, ".gitignore", "private.env\n")
			testkit.Git(t, f.clone, "add", ".gitignore")
			testkit.Git(t, f.clone, "commit", "-qm", "Ignore local settings")
			testkit.Git(t, f.clone, "push", "origin", "main")
			f.OK("task", "create", "--repo", "api", "--objective", "Fix it")
			workspace := f.OK("task", "start", "t_1")["attempt"].(map[string]any)["workspace"].(string)
			f.WaitState("t_1", "done")
			f.OK("task", "accept", "t_1")
			f.gh(t, "pr", "merge", "1", "--repo", f.origin, "--squash")
			switch change {
			case "tracked":
				writeReleaseFile(t, workspace, ".gitignore", "changed\n")
			case "untracked":
				writeReleaseFile(t, workspace, "scratch", "keep me")
			case "ignored":
				writeReleaseFile(t, workspace, "private.env", "keep me")
			case "private commit":
				testkit.Git(t, workspace, "commit", "--allow-empty", "-qm", "Local only, same tree")
			case "nested metadata":
				if err := os.MkdirAll(filepath.Join(workspace, "nested", ".git"), 0o755); err != nil {
					t.Fatal(err)
				}
				writeReleaseFile(t, workspace, "nested/.git/private", "not listed by Git status")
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
	if err := os.Rename(filepath.Join(workspace, "private"), filepath.Join(f.Home, "saved")); err != nil {
		t.Fatal(err)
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
  exit 1
fi
exec '`+git+`' "$@"
`, 0o700)
	f.Path = append([]string{bin}, f.Path...)
	out := f.OK("task", "verify", "t_1")
	if got := toStrings(out["retained"]); !slices.Equal(got, []string{workspace}) {
		t.Fatalf("ambiguous removal not held: %v", out)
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
