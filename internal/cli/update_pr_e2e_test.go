package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"shephrd/internal/testkit"
)

func (f *forgeEnv) reviewFixture(t *testing.T) (string, string) {
	t.Helper()
	f.Script(map[string][][]map[string]any{"t_1": {
		{{"work": "first change"}, {"report": []string{"result", "first seal"}}},
		{{"work": "review change"}, {"report": []string{"result", "review seal"}}},
		{{"work": "further review change"}, {"report": []string{"result", "third seal"}}},
	}})
	return f.startAcceptFixture(t)
}

func (f *forgeEnv) reviewRevision(t *testing.T) (workspace, old, sealed string) {
	t.Helper()
	workspace, old = f.reviewFixture(t)
	f.OK("task", "accept", "t_1")
	sealed = f.resealReview(t, old)
	return
}

func (f *forgeEnv) resealReview(t *testing.T, old string) string {
	t.Helper()
	stop := f.StartDaemon()
	defer stop()
	f.OK("task", "send", "t_1", "Address review without pushing")
	f.Eventually("a different sealed head", func() bool {
		art, ok := f.OK("task", "show", "t_1")["artifact"].(map[string]any)
		return ok && art["commit"] != old
	})
	f.WaitState("t_1", "done")
	return f.OK("task", "show", "t_1")["artifact"].(map[string]any)["commit"].(string)
}

func TestUpdatePRPublishesOnlyTheReviewedSeal(t *testing.T) {
	t.Parallel()
	f := withGitHub(t, "external", "squash")
	ws, old, sealed := f.reviewRevision(t)
	fixtureFile(t, filepath.Join(ws, "private.txt"), "not reviewed\n", 0o600)
	testkit.Git(t, ws, "add", "private.txt")
	testkit.Git(t, ws, "commit", "-qm", "private follow-up")
	writes := f.countWrites(t)
	f.Refused("landing_failed", "task", "accept", "t_1")
	writes("", "")
	if got := testkit.Git(t, f.origin, "rev-parse", attemptRef); got != old {
		t.Fatalf("accept changed the old PR head: %s", got)
	}
	out := f.OK("task", "update-pr", "t_1", "--key", "review")
	f.OK("task", "update-pr", "t_1", "--key", "review")
	writes(attemptRef, "")
	if out["task"].(map[string]any)["state"] != "done" || out["artifact"].(map[string]any)["commit"] != sealed || len(f.pullRequests(t)) != 1 {
		t.Fatalf("update changed the task or PR identity: %v", out)
	}
	if got := testkit.Git(t, f.origin, "rev-parse", attemptRef); got != sealed {
		t.Fatalf("remote head = %s; want sealed %s", got, sealed)
	}
	if files := testkit.Git(t, f.origin, "ls-tree", "--name-only", attemptRef, "private.txt"); files != "" {
		t.Fatalf("private work leaked: %q", files)
	}
	f.gh(t, "pr", "merge", "1", "--repo", f.origin, "--squash")
	f.OK("task", "verify", "t_1")
	landings := f.OK("task", "show", "t_1")["landings"].([]any)
	if proof := landings[2].(map[string]any); proof["sealed_commit"] != sealed || proof["proof"] != "recorded_merge" {
		t.Fatalf("proof did not bind the new seal: %v", proof)
	}
}

func TestUpdatePRAllowsManagedMergeOfTheUpdatedSeal(t *testing.T) {
	t.Parallel()
	f := withGitHub(t, "shephrd", "squash")
	f.forgeFlag(t, "blocked", "")
	_, _, sealed := f.reviewRevision(t)
	writes := f.countWrites(t)
	f.Refused("landing_failed", "task", "accept", "t_1")
	writes("", "")
	f.OK("task", "update-pr", "t_1")
	writes(attemptRef, "")
	if err := os.Remove(filepath.Join(f.Home, ".fakegh", "blocked")); err != nil {
		t.Fatal(err)
	}
	out := f.OK("task", "accept", "t_1")
	writes(attemptRef+"\nrefs/heads/main", "merge")
	landings := f.OK("task", "show", "t_1")["landings"].([]any)
	if out["task"].(map[string]any)["reason"] != "accepted" || len(landings) != 3 ||
		landings[2].(map[string]any)["sealed_commit"] != sealed || len(f.pullRequests(t)) != 1 {
		t.Fatalf("managed accept failed to prove the updated seal: %v, %v", out, landings)
	}
}

func TestUpdatePRRefreshesStackingReadiness(t *testing.T) {
	t.Parallel()
	f := withGitHub(t, "external", "squash")
	_, old := f.reviewFixture(t)
	for _, title := range []string{"Pinned", "Queued"} {
		f.OK("task", "create", "--repo", "api", "--title", title, "--objective", "Stack", "--after", "t_1")
	}
	f.OK("task", "accept", "t_1")
	f.OK("task", "start", "t_2")
	f.WaitState("t_2", "done")
	sealed := f.resealReview(t, old)
	f.Refused("not_ready", "task", "start", "t_3")
	if !strings.Contains(strings.Join(eventNames(f.Env, "t_2"), " "), "dependency.changed") {
		t.Fatal("pinned child was not told about the new seal")
	}
	f.OK("task", "update-pr", "t_1")
	f.Refused("not_proven", "task", "accept", "t_2")
	attempt := f.OK("task", "start", "t_3")["attempt"].(map[string]any)
	if attempt["base"] != sealed {
		t.Fatalf("queued child did not stack on the newly published seal: %v", attempt)
	}
	f.WaitState("t_3", "done")
}

func TestUpdatePRRefusesUnsafePreflight(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{
		"merged", "closed", "moved head", "missing head", "changed PR head", "wrong base", "missing base",
		"unreadable", "incomplete", "wrong origin", "offline origin", "different push url", "old host",
		"no grant", "legacy", "externally registered", "external", "wrong attempt", "nonfastforward",
		"merge mode changed", "unchanged",
	} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()
			f := withGitHub(t, "external", "squash")
			ws, old := f.reviewFixture(t)
			if variant == "external" || variant == "legacy" || variant == "externally registered" {
				f.externalPR(t, old, "main")
			} else {
				f.OK("task", "accept", "t_1")
			}
			if variant == "nonfastforward" {
				testkit.Git(t, ws, "reset", "--hard", "HEAD^")
			}
			sealed := old
			if variant != "unchanged" && variant != "wrong attempt" {
				sealed = f.resealReview(t, old)
			}
			kind := "landing_failed"
			var restore func()
			switch variant {
			case "merged":
				f.gh(t, "pr", "merge", "1", "--repo", f.origin, "--squash")
			case "closed", "changed PR head", "wrong base", "incomplete":
				f.editPRs(t, func(prs []map[string]any) []map[string]any {
					switch variant {
					case "closed":
						prs[0]["state"] = "CLOSED"
					case "changed PR head":
						prs[0]["merged_head"] = sealed
					case "wrong base":
						prs[0]["base"] = "release"
					case "incomplete":
						prs[0]["base"] = ""
					}
					return prs
				})
			case "moved head":
				testkit.Git(t, ws, "push", "-q", "origin", sealed+":"+attemptRef)
			case "missing head":
				testkit.Git(t, f.origin, "update-ref", "-d", attemptRef)
			case "missing base":
				testkit.Git(t, f.origin, "update-ref", "-d", "refs/heads/main")
			case "unreadable":
				f.forgeFlag(t, "view-unavailable", "")
			case "wrong origin":
				testkit.Git(t, f.clone, "remote", "set-url", "origin", f.origin+".other")
			case "different push url":
				testkit.Git(t, f.clone, "remote", "set-url", "--push", "origin", f.origin+".other")
			case "old host":
				restore = f.simulateOldPublicationHost(t)
				kind = "usage"
			case "no grant", "merge mode changed":
				cfg := mustRead(t, f.ConfigPath())
				if variant == "no grant" {
					cfg = strings.Replace(cfg, `actions = ["land", "discard"]`, `actions = ["discard"]`, 1)
					kind = "not_granted"
				} else {
					cfg = strings.Replace(cfg, `merge = "external"`, `merge = "shephrd"`, 1)
				}
				fixtureFile(t, f.ConfigPath(), cfg, 0o600)
			case "legacy", "externally registered":
				db := f.database(t)
				if _, err := db.Exec(`INSERT INTO landings(task, artifact, mode, outcome, pull_request, detail, time, effective_base)
					SELECT task, id, 'pull_request', 'published', '1', 'https://example.test/pull/1', sealed_at, 'main' FROM artifacts WHERE task = 1 ORDER BY id LIMIT 1`); err != nil {
					t.Fatal(err)
				}
				if variant == "externally registered" {
					if _, err := db.Exec(`INSERT INTO events(name, caller, task, attempt, time, data)
						SELECT 'pull_request.registered', 'driver:main', task, 1, time,
							json_object('artifact', 'a_' || artifact, 'pull_request', pull_request, 'url', detail, 'target', effective_base)
						FROM landings WHERE task = 1`); err != nil {
						t.Fatal(err)
					}
				}
			case "wrong attempt":
				f.OK("task", "retry", "t_1")
				f.WaitState("t_1", "done")
			}
			writes := f.countWrites(t)
			if variant == "offline origin" {
				if err := os.Rename(f.origin, f.origin+".offline"); err != nil {
					t.Fatal(err)
				}
				restore = func() {
					if err := os.Rename(f.origin+".offline", f.origin); err != nil {
						t.Fatal(err)
					}
				}
			}
			f.Refused(kind, "task", "update-pr", "t_1")
			if restore != nil {
				restore()
			}
			writes("", "")
			if strings.Contains(strings.Join(eventNames(f.Env, "t_1"), " "), "pull_request.update_started") {
				t.Fatal("read-only refusal recorded update intent")
			}
		})
	}
}

func TestUpdatePRRequiresAnAuthenticatedOwnerAndUnrevokedGrant(t *testing.T) {
	t.Parallel()
	f := withGitHub(t, "external", "squash")
	f.Script(map[string][][]action{
		"t_1": {
			{
				{"shephrd": []string{"task", "create", "--repo", "api", "--objective", "Implement"}},
				{"shephrd": []string{"task", "start", "t_2"}},
				{"report": []string{"note", "Waiting on t_2"}},
			},
			{
				{"shephrd": []string{"task", "accept", "t_2"}},
				{"report": []string{"note", "Published"}},
			},
			{
				{"shephrd": []string{"task", "send", "t_2", "Address review"}},
				{"report": []string{"note", "Waiting on review changes"}},
			},
			{
				{"shephrd": []string{"task", "update-pr", "t_2"}},
				{"report": []string{"note", "Update refused"}},
			},
		},
		"t_2": {
			{{"work": "initial change"}, {"report": []string{"result", "first seal"}}},
			{{"work": "review change"}, {"shephrd": []string{"task", "update-pr", "t_2"}}, {"report": []string{"result", "new seal"}}},
		},
	})
	f.OK("task", "create", "--role", "driver", "--repo", "api", "--objective", "Own api")
	f.OK("grant", "land", "--to", "t_1", "--reason", "Approved")
	f.OK("task", "start", "t_1")
	f.WaitState("t_2", "done")
	stop := f.StartDaemon()
	defer stop()
	f.Eventually("managed owner publication", func() bool { return f.Task("t_2")["milestone"] == "published" })
	old := f.OK("task", "show", "t_2")["artifact"].(map[string]any)["commit"]
	f.OK("grant", "revoke", "g_1")
	writes := f.countWrites(t)
	f.OK("task", "send", "t_1", "Have the worker reseal")
	f.Eventually("worker reseal", func() bool {
		a, ok := f.OK("task", "show", "t_2")["artifact"].(map[string]any)
		return ok && a["commit"] != old && f.Task("t_2")["state"] == "done"
	})
	f.Eventually("revoked grant refusal", func() bool {
		return strings.Contains(strings.Join(commandErrors(f.Env, "t_1"), " "), "not_granted")
	})
	if errs := strings.Join(commandErrors(f.Env, "t_2"), " "); !strings.Contains(errs, "not_owner") {
		t.Fatalf("worker update did not reach the owner gate: %s", errs)
	}
	writes("", "")
}

func TestUpdatePRLeasesExactHeadAndRequiresPositivePushEvidence(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"moved", "deleted", "same SHA"} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()
			f := withGitHub(t, "external", "squash")
			_, old, sealed := f.reviewRevision(t)
			competing := testkit.Git(t, f.origin, "rev-parse", "main")
			if variant == "same SHA" {
				competing = sealed
				testkit.Git(t, f.origin, "fetch", "--no-write-fetch-head", f.clone, sealed)
			}
			update := "update-ref '" + attemptRef + "' '" + competing + "' '" + old + "'"
			if variant == "deleted" {
				update = "update-ref -d '" + attemptRef + "' '" + old + "'"
			}
			receivePack := filepath.Join(f.Home, "race-receive-pack")
			fixtureFile(t, receivePack, "#!/bin/sh\nset -eu\ngit --git-dir=\"$1\" "+update+"\nexec git-receive-pack \"$@\"\n", 0o700)
			testkit.Git(t, f.clone, "config", "remote.origin.receivepack", "'"+receivePack+"'")
			writes := f.countWrites(t)
			r := f.Refused("landing_failed", "task", "update-pr", "t_1")
			if variant == "same SHA" && !strings.Contains(r["message"].(string), "did not confirm a fast-forward") {
				t.Fatal(r)
			}
			writes("", "")
			if got := testkit.Git(t, f.clone, "ls-remote", "origin", attemptRef); variant == "deleted" && got != "" || variant != "deleted" && got != competing+"\t"+attemptRef {
				t.Fatalf("competing branch was overwritten: %s", got)
			}
			f.refusedProof(t, "t_1", 1)
			if got := f.OK("task", "show", "t_1")["landings"].([]any); len(got) != 1 {
				t.Fatalf("recorded an update from unsuccessful push: %v", got)
			}
		})
	}
}

func TestUpdatePRDoesNotPublishAfterLosingConfirmation(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"merged old", "merged new", "closed", "unreadable", "retargeted", "resealed", "competing command"} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()
			f := withGitHub(t, "external", "squash")
			ws, old, sealed := f.reviewRevision(t)
			writes := f.countWrites(t)
			waiting, release := filepath.Join(f.Home, "waiting"), filepath.Join(f.Home, "release")
			gh := filepath.Join(f.Home, "ghbin", "gh")
			wantHeads, wantForge := attemptRef, ""
			run := func() testkit.Result { return f.Run("", "task", "update-pr", "t_1", "--key", "review") }
			var result testkit.Result
			current := sealed
			switch variant {
			case "merged old":
				fixtureFile(t, filepath.Join(f.clone, ".git", "hooks", "pre-push"),
					"#!/bin/sh\nexec '"+gh+"' pr merge 1 --repo '"+f.origin+"' --squash\n", 0o700)
				wantHeads, wantForge = "refs/heads/main\n"+attemptRef, "merge"
				result = run()
			case "merged new":
				wrapper := filepath.Join(f.Home, "postmerge", "gh")
				fixtureFile(t, wrapper, "#!/bin/sh\nset -eu\n"+
					"if [ \"$2\" = view ] && [ \"$(git --git-dir='"+f.origin+"' rev-parse '"+attemptRef+"')\" = '"+sealed+"' ]; then\n"+
					"  '"+gh+"' pr merge 1 --repo '"+f.origin+"' --squash\nfi\nexec '"+gh+"' \"$@\"\n", 0o700)
				f.Path = append([]string{filepath.Dir(wrapper)}, f.Path...)
				wantHeads, wantForge = attemptRef+"\nrefs/heads/main", "merge"
				result = run()
			default:
				fixtureFile(t, filepath.Join(f.origin, "hooks", "post-receive"),
					"#!/bin/sh\ntouch '"+waiting+"'\nn=0\nwhile [ ! -f '"+release+"' ] && [ \"$n\" -lt 400 ]; do sleep 0.05; n=$((n+1)); done\n", 0o700)
				t.Cleanup(func() { os.WriteFile(release, nil, 0o600) })
				results := make(chan testkit.Result, 1)
				go func() { results <- run() }()
				f.Eventually("a real fast-forward awaiting inspection", func() bool {
					_, err := os.Stat(waiting)
					return err == nil
				})
				switch variant {
				case "closed", "retargeted":
					f.editPRs(t, func(prs []map[string]any) []map[string]any {
						if variant == "closed" {
							prs[0]["state"] = "CLOSED"
						} else {
							prs[0]["base"] = "release"
						}
						return prs
					})
				case "unreadable":
					f.forgeFlag(t, "view-unavailable", "")
				case "resealed":
					current = f.resealReview(t, sealed)
				case "competing command":
					f.Refused("landing_failed", "task", "update-pr", "t_1", "--key", "review")
				}
				fixtureFile(t, release, "", 0o600)
				result = <-results
			}
			writes(wantHeads, wantForge)
			if variant == "competing command" {
				if result.Code != 0 || len(f.OK("task", "show", "t_1")["landings"].([]any)) != 2 {
					t.Fatalf("lost the successful update: %+v", result)
				}
				return
			}
			refused := result.Refusal(t, "landing_failed")["message"].(string)
			if !strings.Contains(refused, "advanced to "+sealed) || !strings.Contains(refused, "not confirmed included") ||
				strings.Contains(refused, "this update is not in the merge") != (variant == "merged old") {
				t.Fatalf("incorrect race diagnostic: %s", refused)
			}
			if got := testkit.Git(t, f.origin, "rev-parse", attemptRef); got != sealed {
				t.Fatalf("updated branch was not retained: %s", got)
			}
			testkit.Git(t, ws, "cat-file", "-e", current+"^{commit}")
			f.refusedProof(t, "t_1", 1)
			if landings := f.OK("task", "show", "t_1")["landings"].([]any); len(landings) != 1 {
				t.Fatalf("post-push failure published evidence: %v", landings)
			}
			if variant == "unreadable" {
				if err := os.Remove(filepath.Join(f.Home, ".fakegh", "view-unavailable")); err != nil {
					t.Fatal(err)
				}
				f.Refused("landing_failed", "task", "update-pr", "t_1", "--key", "review")
				testkit.Git(t, f.origin, "update-ref", attemptRef, old, sealed)
				f.Refused("landing_failed", "task", "update-pr", "t_1")
				writes(wantHeads, wantForge)
			}
		})
	}
}
