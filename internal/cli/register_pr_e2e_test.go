package cli_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"shephrd/internal/testkit"
)

const externalBranch = "shephrd/t_1/1"

func (f *forgeEnv) externalDraft(t *testing.T, ws string) {
	t.Helper()
	testkit.Git(t, ws, "push", "-q", "origin", "HEAD:refs/heads/"+externalBranch)
	f.gh(t, "pr", "create", "--repo", f.origin, "--head", externalBranch, "--base", "main", "--draft", "--title", "External draft")
}

func (f *forgeEnv) externalSquash(t *testing.T) {
	t.Helper()
	f.editPRs(t, func(prs []map[string]any) []map[string]any { prs[0]["isDraft"] = false; return prs })
	f.gh(t, "pr", "merge", "1", "--repo", f.origin, "--squash")
}

func (f *forgeEnv) guardRemote(t *testing.T) {
	t.Helper()
	log := filepath.Join(f.Home, ".fakegh", "mutations")
	before, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	refs := testkit.Git(t, f.origin, "show-ref")
	localRefs := testkit.Git(t, f.clone, "show-ref")
	fence := filepath.Join(f.Home, "git-receive")
	fixtureFile(t, filepath.Join(f.origin, "hooks", "pre-receive"), "#!/bin/sh\ntouch '"+fence+"'\nexit 1\n", 0o700)
	t.Cleanup(func() {
		after, err := os.ReadFile(log)
		if err != nil || string(after) != string(before) || testkit.Git(t, f.origin, "show-ref") != refs || testkit.Git(t, f.clone, "show-ref") != localRefs {
			t.Error("registration or verify wrote a ref or mutated the forge")
		}
		if _, err := os.Stat(fence); !os.IsNotExist(err) {
			t.Error("registration or verify attempted a push")
		}
	})
}

func TestRegisterExternalDraftAndVerifyPushedReview(t *testing.T) {
	f := withGitHub(t, "external", "squash")
	ws, old := f.reviewFixture(t)
	f.externalDraft(t, ws)
	f.refusedProof(t, "t_1", 1)
	f.OK("task", "register-pr", "t_1", "https://example.test/pull/1")
	f.OK("task", "register-pr", "t_1", "1")
	head := f.resealReview(t, old)
	testkit.Git(t, ws, "push", "-q", "origin", "HEAD:refs/heads/"+externalBranch)
	f.OK("task", "register-pr", "t_1", "1")
	f.externalSquash(t)
	f.guardRemote(t)
	f.Refused("landing_failed", "task", "accept", "t_1")
	out := f.OK("task", "verify", "t_1")
	if out["task"].(map[string]any)["reason"] != "accepted" || out["artifact"].(map[string]any)["commit"] != head {
		t.Fatal(out)
	}
	proof := f.OK("task", "show", "t_1")["landings"].([]any)[0].(map[string]any)
	if proof["expected_tree"] == nil || proof["expected_tree"] != proof["carrier_tree"] {
		t.Fatal(proof)
	}
}

func (f *forgeEnv) countEvents(t *testing.T, name string) int {
	t.Helper()
	var n int
	if err := f.database(t).QueryRow(`SELECT COUNT(*) FROM events WHERE task = 1 AND name = ?`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestWorkerRegistersOwnDraftBeforeSealing(t *testing.T) {
	f := withGitHub(t, "external", "squash")
	register := filepath.Join(f.Home, ".fakeharness", "register")
	seal := filepath.Join(f.Home, ".fakeharness", "seal")
	f.Script(map[string][][]action{"t_1": {{{"work": "first"}, {"wait": "register"}, {"shephrd": []string{"task", "register-pr", "1"}},
		{"shephrd": []string{"task", "register-pr", "https://example.test/pull/1"}}, {"wait": "seal"}, {"report": []string{"result", "done"}}}}})
	f.OK("task", "create", "--repo", "api", "--objective", "External draft")
	ws := f.OK("task", "start", "t_1")["attempt"].(map[string]any)["workspace"].(string)
	f.Eventually("committed work", func() bool { return testkit.Git(t, ws, "log", "-1", "--format=%s") == "first" })
	f.externalDraft(t, ws)
	f.guardRemote(t)
	f.Refused("usage", "task", "register-pr", "1")
	fixtureFile(t, register, "", 0o600)
	f.Eventually("worker registration", func() bool { return f.countEvents(t, "pull_request.registered") == 1 })
	fixtureFile(t, seal, "", 0o600)
	f.WaitState("t_1", "done")
	if t1 := f.OK("task", "show", "t_1")["task"].(map[string]any); t1["milestone"] != nil || f.countEvents(t, "pull_request.registered") != 1 {
		t.Fatalf("registration created readiness or duplicate checkpoints: %v", t1)
	}
	f.Refused("not_proven", "task", "verify", "t_1")
	f.Refused("landing_failed", "task", "accept", "t_1")
}

func TestBackfillDeletedExternalSquash(t *testing.T) {
	f := withGitHub(t, "external", "squash")
	ws, head := f.startAcceptFixture(t)
	f.externalDraft(t, ws)
	f.externalSquash(t)
	testkit.Git(t, f.clone, "push", "-q", "origin", ":"+attemptRef)
	f.refusedProof(t, "t_1", 1)
	f.guardRemote(t)
	f.Refused("not_proven", "task", "register-pr", "t_1", "1")
	f.editPRs(t, func(p []map[string]any) []map[string]any {
		p[0]["head_review"] = testkit.Git(t, ws, "rev-parse", "HEAD^")
		return p
	})
	f.Refused("not_proven", "task", "register-pr", "t_1", "1")
	if f.countEvents(t, "pull_request.registered") != 0 {
		t.Fatal("missing or wrong-SHA review created a checkpoint")
	}
	f.editPRs(t, func(p []map[string]any) []map[string]any { p[0]["head_review"] = head; return p })
	r := f.OK("task", "register-pr", "t_1", "1")
	if r["review_id"] != "123" || r["prior_seal"] == nil || r["head"] != head || f.Task("t_1")["state"] != "done" {
		t.Fatal(r)
	}
	f.OK("task", "register-pr", "t_1", "1")
	f.OK("task", "verify", "t_1")
}

func TestBackfillRequiresExactPremergeSealFromSameAttempt(t *testing.T) {
	t.Parallel()
	f := withGitHub(t, "external", "squash")
	f.Script(map[string][][]action{"t_1": {
		{{"work": "initial"}, {"report": []string{"result", "first seal"}}},
		{{"report": []string{"result", "postmerge seal"}}},
	}})
	ws, old := f.startAcceptFixture(t)
	fixtureFile(t, filepath.Join(ws, "reviewed"), "later work", 0o600)
	testkit.Git(t, ws, "add", "reviewed")
	testkit.Git(t, ws, "commit", "-qm", "unsealed change")
	head := testkit.Git(t, ws, "rev-parse", "HEAD")
	f.externalDraft(t, ws)
	f.externalSquash(t)
	testkit.Git(t, f.clone, "push", "-q", "origin", ":"+attemptRef)
	f.editPRs(t, func(p []map[string]any) []map[string]any { p[0]["head_review"] = head; return p })
	if got := f.resealReview(t, old); got != head {
		t.Fatalf("postmerge seal = %s; want %s", got, head)
	}
	f.guardRemote(t)
	checkMissingSeal := func() {
		t.Helper()
		result := f.Run("", "task", "register-pr", "t_1", "1").Refusal(t, "not_proven")
		if result["message"] != "backfill requires an exact seal of the historical head in this attempt before the merge" {
			t.Fatal(result)
		}
	}
	checkMissingSeal()
	if _, err := f.database(t).Exec(`INSERT INTO artifacts(task, attempt, run, kind, commit_sha, branch, base, text, sealed_at)
		SELECT task, 2, run, kind, ?, branch, base, text, sealed_at FROM artifacts WHERE task = 1 AND commit_sha = ?`, head, old); err != nil {
		t.Fatal(err)
	}
	checkMissingSeal()
	f.refusedProof(t, "t_1", 1)
	if f.countEvents(t, "pull_request.registered") != 0 {
		t.Fatal("ineligible seals created a checkpoint")
	}
}

func TestTrackedPublicationSurvivesLaterFailedLanding(t *testing.T) {
	for _, reseal := range []bool{false, true} {
		name := "exact artifact"
		if reseal {
			name = "new artifact at same SHA"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := withGitHub(t, "external", "squash")
			f.Script(map[string][][]action{"t_1": {
				{{"work": "initial"}, {"report": []string{"result", "published seal"}}},
				{{"report": []string{"result", "same SHA reseal"}}},
			}})
			_, head := f.startAcceptFixture(t)
			published := f.OK("task", "accept", "t_1")["artifact"].(map[string]any)["id"]
			if reseal {
				stop := f.StartDaemon()
				f.OK("task", "send", "t_1", "Seal the same commit again")
				f.Eventually("a new artifact for the same SHA", func() bool {
					a, ok := f.OK("task", "show", "t_1")["artifact"].(map[string]any)
					return ok && a["id"] != published && a["commit"] == head
				})
				f.WaitState("t_1", "done")
				stop()
			}
			if _, err := f.database(t).Exec(`INSERT INTO landings(task, artifact, mode, outcome, pull_request, detail, time)
				SELECT t.id, t.artifact, 'pull_request', 'failed', '1', 'https://example.test/pull/1', a.sealed_at
				FROM tasks t JOIN artifacts a ON a.id = t.artifact WHERE t.id = 1`); err != nil {
				t.Fatal(err)
			}
			f.externalSquash(t)
			testkit.Git(t, f.clone, "push", "-q", "origin", ":"+attemptRef)
			f.editPRs(t, func(p []map[string]any) []map[string]any { p[0]["head_review"] = head; return p })
			f.guardRemote(t)
			result := f.Run("", "task", "register-pr", "t_1", "1").Refusal(t, "not_proven")
			if result["message"] != "the PR already belongs to another attempt or Shephrd publication has started" || f.countEvents(t, "pull_request.registered") != 0 {
				t.Fatal(result)
			}
			if reseal {
				f.refusedProof(t, "t_1", 1)
				return
			}
			out := f.OK("task", "verify", "t_1")
			if out["artifact"].(map[string]any)["id"] != published || out["task"].(map[string]any)["reason"] != "accepted" {
				t.Fatal(out)
			}
		})
	}
}

func TestVerifyRefusesConcurrentReseal(t *testing.T) {
	for _, mode := range []string{"ancestry", "recorded", "registered"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := withGitHub(t, "external", "squash")
			f.Script(map[string][][]action{"t_1": {{{"work": "initial"}, {"report": []string{"result", "first"}}}, {{"report": []string{"result", "same SHA reseal"}}}}})
			ws, head := f.startAcceptFixture(t)
			match := `test "$3" = write-tree`
			switch mode {
			case "ancestry":
				testkit.Git(t, ws, "push", "-q", "origin", "HEAD:refs/heads/main")
				match = `test "$3 $4 $5" = "merge-base --is-ancestor ` + head + `"`
			case "recorded":
				f.OK("task", "accept", "t_1")
				f.externalSquash(t)
			case "registered":
				f.externalDraft(t, ws)
				f.OK("task", "register-pr", "t_1", "1")
				f.externalSquash(t)
			}
			git, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(f.Home, "git-shim")
			entered, resume := filepath.Join(bin, "entered"), filepath.Join(bin, "resume")
			fixtureFile(t, filepath.Join(bin, "git"), "#!/bin/sh\nif "+match+" && [ ! -e '"+entered+"' ]; then\n touch '"+entered+"'\n while [ ! -e '"+resume+"' ]; do sleep 0.05; done\nfi\nexec '"+git+"' \"$@\"\n", 0o700)
			f.Path = append([]string{bin}, f.Path...)
			defer os.WriteFile(resume, nil, 0o600)
			old := f.OK("task", "show", "t_1")["artifact"].(map[string]any)["id"]
			pending := make(chan testkit.Result, 1)
			go func() { pending <- f.Run("", "task", "verify", "t_1") }()
			f.Eventually("verification paused inside Git proof", func() bool { _, err := os.Stat(entered); return err == nil })
			stop := f.StartDaemon()
			defer stop()
			f.OK("task", "send", "t_1", "Seal the same commit again")
			f.Eventually("current seal changed while proof was paused", func() bool {
				a, ok := f.OK("task", "show", "t_1")["artifact"].(map[string]any)
				return ok && a["id"] != old && a["commit"] == head
			})
			fixtureFile(t, resume, "", 0o600)
			(<-pending).Refusal(t, "stale_result")
			if f.Task("t_1")["state"] != "done" || f.countEvents(t, "task.delivered") != 0 || f.countEvents(t, "pull_request.proven") != 0 {
				t.Fatal("old proof affected the new seal")
			}
		})
	}
}
