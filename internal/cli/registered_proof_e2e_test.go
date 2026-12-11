package cli_test

import (
	"os"
	"path/filepath"
	"testing"

	"shephrd/internal/testkit"
)

func TestExternalRegistrationRejectsUnconfirmedIdentity(t *testing.T) {
	for _, violation := range []string{"fork", "ambiguous", "ref", "base", "url", "different pushed head", "stale attempt"} {
		t.Run(violation, func(t *testing.T) {
			t.Parallel()
			f := withGitHub(t, "external", "squash")
			ws, head := f.startAcceptFixture(t)
			f.externalDraft(t, ws)
			if violation == "stale attempt" {
				f.OK("task", "retry", "t_1")
				f.WaitState("t_1", "done")
			}
			id, kind := "1", "landing_failed"
			f.editPRs(t, func(p []map[string]any) []map[string]any {
				switch violation {
				case "fork":
					p[0]["head_repo_id"] = 42
				case "ambiguous":
					p = append(p, map[string]any{"repo": f.origin, "number": 2, "head": attemptHead, "base": "main", "state": "CLOSED"})
				case "ref":
					p[0]["head"], p[0]["api_head"] = "shephrd/t_1/2", head
				case "base":
					p[0]["base"], kind = "other", "not_proven"
				case "url":
					id = "https://github.com/other/repo/pull/1"
				case "different pushed head":
					p[0]["api_head"], kind = testkit.Git(t, ws, "rev-parse", "HEAD^"), "not_proven"
				}
				return p
			})
			f.guardRemote(t)
			f.Refused(kind, "task", "register-pr", "t_1", id)
			if f.countEvents(t, "pull_request.registered") != 0 {
				t.Fatal("failed evidence registered a PR")
			}
		})
	}
}

func TestRegisteredPRDoesNotFallBackToAncestry(t *testing.T) {
	f := withGitHub(t, "external", "squash")
	ws, _ := f.startAcceptFixture(t)
	f.externalDraft(t, ws)
	f.OK("task", "register-pr", "t_1", "1")
	testkit.Git(t, ws, "push", "-q", "origin", "HEAD:refs/heads/main")
	f.guardRemote(t)
	f.refusedProof(t, "t_1", 1)
	f.Refused("landing_failed", "task", "accept", "t_1")
}

func TestRegisteredSquashRespectsLocalRecovery(t *testing.T) {
	for _, mode := range []string{"clean", "ignored", "committed after seal", "neutral merge", "later neutral merge", "private merge", "unreported push", "missing carrier", "wrong carrier", "off-default carrier"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := withGitHub(t, "external", "squash")
			f.Script(map[string][][]action{"t_1": {
				{{"work": "initial"}, {"report": []string{"result", "first"}}},
				{{"report": []string{"result", "second"}}},
			}})
			ws, head := f.startAcceptFixture(t)
			f.externalDraft(t, ws)
			f.OK("task", "register-pr", "t_1", "1")
			fixtureFile(t, filepath.Join(f.clone, "upstream"), "different file", 0o600)
			testkit.Git(t, f.clone, "add", "upstream")
			testkit.Git(t, f.clone, "commit", "-qm", "advance default")
			testkit.Git(t, f.clone, "push", "-q", "origin", "main")
			premerge := testkit.Git(t, f.clone, "rev-parse", "main")
			localCommit := func() {
				fixtureFile(t, filepath.Join(ws, "private"), "keep these bytes", 0o600)
				testkit.Git(t, ws, "add", "private")
				testkit.Git(t, ws, "commit", "-qm", "private work")
			}
			if mode == "unreported push" {
				localCommit()
				testkit.Git(t, ws, "push", "-q", "origin", "HEAD:"+attemptRef)
			}
			f.externalSquash(t)
			switch mode {
			case "committed after seal":
				localCommit()
			case "ignored":
				fixtureFile(t, filepath.Join(f.clone, ".git", "info", "exclude"), "private\n", 0o600)
				fixtureFile(t, filepath.Join(ws, "private"), "keep these bytes", 0o600)
			case "neutral merge", "later neutral merge", "private merge":
				if mode == "later neutral merge" {
					f.checkoutMain(t)
					fixtureFile(t, filepath.Join(f.clone, "later"), "after the carrier", 0o600)
					testkit.Git(t, f.clone, "add", "later")
					testkit.Git(t, f.clone, "commit", "-qm", "later default change")
					testkit.Git(t, f.clone, "push", "-q", "origin", "main")
					premerge = testkit.Git(t, f.clone, "rev-parse", "main")
				}
				testkit.Git(t, ws, "merge", "--no-commit", "--no-ff", premerge)
				if mode == "private merge" {
					localCommit()
				} else {
					testkit.Git(t, ws, "commit", "-qm", "neutral integration")
				}
				f.resealReview(t, head)
			case "wrong carrier", "missing carrier", "off-default carrier":
				carrier := map[string]string{"wrong carrier": premerge, "off-default carrier": head}[mode]
				f.editPRs(t, func(p []map[string]any) []map[string]any { p[0]["merge_commit"] = carrier; return p })
			}
			f.guardRemote(t)
			local := testkit.Git(t, ws, "rev-parse", "HEAD")
			switch mode {
			case "private merge", "unreported push", "wrong carrier", "missing carrier", "off-default carrier":
				f.refusedProof(t, "t_1", 1)
				if testkit.Git(t, ws, "rev-parse", "HEAD") != local {
					t.Fatal("local commit lost")
				}
			default:
				f.Eventually("run exited", func() bool { return f.OK("task", "log", "t_1")["run"].(map[string]any)["liveness"] == "exited" })
				out := f.OK("task", "verify", "t_1")
				if out["task"].(map[string]any)["state"] != "closed" {
					t.Fatal(out)
				}
				if mode == "ignored" || mode == "committed after seal" {
					if testkit.Git(t, ws, "rev-parse", "HEAD") != local || mustReadIfExists(filepath.Join(ws, "private")) != "keep these bytes" {
						t.Fatal("local work not retained")
					}
				} else if _, err := os.Stat(ws); !os.IsNotExist(err) {
					t.Fatalf("clean proved workspace not released: %v, %v", err, out)
				}
			}
		})
	}
}
