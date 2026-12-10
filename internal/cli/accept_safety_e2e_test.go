package cli_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"shephrd/internal/testkit"
)

const attemptHead = "shephrd/t_1/1"
const attemptRef = "refs/heads/" + attemptHead

func fixtureFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func (f *forgeEnv) forgeFlag(t *testing.T, name, body string) {
	t.Helper()
	fixtureFile(t, filepath.Join(f.Home, ".fakegh", name), body, 0o600)
}

func (f *forgeEnv) countWrites(t *testing.T) func(wantHeads, wantForge string) {
	t.Helper()
	receive := filepath.Join(f.Home, "received")
	forge := filepath.Join(f.Home, ".fakegh", "mutations")
	fixtureFile(t, filepath.Join(f.origin, "hooks", "pre-receive"), "#!/bin/sh\nwhile read old new ref; do printf '%s\\n' \"$ref\"; done >> '"+receive+"'\n", 0o700)
	previous := mustReadIfExists(forge)
	return func(wantHeads, wantForge string) {
		t.Helper()
		gotHeads := strings.TrimSpace(mustReadIfExists(receive))
		gotForge := strings.TrimSpace(strings.TrimPrefix(mustReadIfExists(forge), previous))
		if gotHeads != wantHeads || gotForge != wantForge {
			t.Errorf("receive refs = %q, forge mutations = %q; want %q, %q", gotHeads, gotForge, wantHeads, wantForge)
		}
	}
}

func (f *forgeEnv) startAcceptFixture(t *testing.T) (string, string) {
	t.Helper()
	f.OK("task", "create", "--repo", "api", "--objective", "Fixture only")
	ws := f.OK("task", "start", "t_1")["attempt"].(map[string]any)["workspace"].(string)
	f.WaitState("t_1", "done")
	return ws, f.OK("task", "show", "t_1")["artifact"].(map[string]any)["commit"].(string)
}

func (f *forgeEnv) externalPR(t *testing.T, head, base string) {
	t.Helper()
	testkit.Git(t, f.clone, "push", "-q", "origin", head+":"+attemptRef)
	f.gh(t, "pr", "create", "--repo", f.origin, "--head", attemptHead, "--base", base, "--title", "External review")
}

func TestAcceptDoesNotRepublishExistingPullRequests(t *testing.T) {
	for _, variant := range []string{"external retained", "external deleted and retargeted", "external resealed local merge", "recorded deleted", "recorded reseal", "external open", "external merge races accept"} {
		t.Run(variant, func(t *testing.T) {
			f := withGitHub(t, "external", "squash")
			localMerge := variant == "external resealed local merge"
			reseal := localMerge || variant == "recorded reseal"
			if reseal {
				f.Script(map[string][][]map[string]any{"t_1": {
					{{"work": "initial change"}, {"report": []string{"result", "initial seal"}}},
					{{"report": []string{"result", "resealed result"}}},
				}})
			}
			ws, sealed := f.startAcceptFixture(t)
			base := "main"
			if variant == "external deleted and retargeted" {
				base = "release"
				testkit.Git(t, f.clone, "push", "-q", "origin", "HEAD:refs/heads/release")
			}
			if strings.HasPrefix(variant, "recorded") {
				f.OK("task", "accept", "t_1")
			} else {
				f.externalPR(t, sealed, "main")
				if base != "main" {
					f.gh(t, "pr", "edit", "1", "--repo", f.origin, "--base", base)
				}
			}
			fixtureFile(t, filepath.Join(ws, "review.txt"), "review fix\n", 0o644)
			testkit.Git(t, ws, "add", "review.txt")
			testkit.Git(t, ws, "commit", "-qm", "review fix")
			testkit.Git(t, ws, "push", "-q", "origin", "HEAD:"+attemptRef)
			if localMerge {
				fixtureFile(t, filepath.Join(f.clone, "main-advance.txt"), "upstream change\n", 0o644)
				testkit.Git(t, f.clone, "add", "main-advance.txt")
				testkit.Git(t, f.clone, "commit", "-qm", "main advances")
				testkit.Git(t, f.clone, "push", "-q", "origin", "main")
				testkit.Git(t, ws, "fetch", "-q", "origin", "main")
				testkit.Git(t, ws, "merge", "-q", "--no-ff", "-m", "integrate main locally", "FETCH_HEAD")
			}
			if reseal {
				stop := f.StartDaemon()
				f.OK("task", "send", "t_1", "Seal current workspace")
				f.Eventually("updated sealed result", func() bool {
					art, ok := f.OK("task", "show", "t_1")["artifact"].(map[string]any)
					return ok && art["commit"] != sealed
				})
				f.WaitState("t_1", "done")
				stop()
			}
			if variant == "external merge races accept" {
				f.forgeFlag(t, "list-race-merge", "")
			} else if variant != "external open" {
				f.gh(t, "pr", "merge", "1", "--repo", f.origin, "--squash")
			}
			if strings.Contains(variant, "deleted") {
				testkit.Git(t, f.clone, "push", "-q", "origin", ":"+attemptRef)
			}
			if localMerge {
				if carrierTree, sealTree := testkit.Git(t, f.origin, "rev-parse", "main^{tree}"), testkit.Git(t, ws, "rev-parse", "HEAD^{tree}"); carrierTree != sealTree {
					t.Fatalf("expected squash and unpushed seal to have the same tree: %s != %s", carrierTree, sealTree)
				}
				f.Refused("not_proven", "task", "verify", "t_1")
			}
			remote := func() string { return testkit.Git(t, f.clone, "ls-remote", "origin", attemptRef) }
			before := remote()
			landings := f.OK("task", "show", "t_1")["landings"]
			writes := f.countWrites(t)
			result := f.Run("", "task", "accept", "t_1")
			if variant == "external merge races accept" {
				writes("refs/heads/main", "")
				if f.pullRequests(t)[0]["state"] != "MERGED" {
					t.Error("fixture did not race a real squash merge")
				}
			} else {
				writes("", "")
			}
			if result.Code == 0 || !strings.Contains(result.Stderr, "landing_failed") {
				t.Errorf("wanted refusal, got %+v", result)
			}
			if after := remote(); after != before || len(f.pullRequests(t)) != 1 {
				t.Errorf("head %q -> %q, PRs %v", before, after, f.pullRequests(t))
			}
			shown := f.OK("task", "show", "t_1")
			if !reflect.DeepEqual(shown["landings"], landings) || f.Task("t_1")["state"] != "done" {
				t.Errorf("refusal changed landing or task state: %v, %v", shown["landings"], shown["task"])
			}
		})
	}
}

func TestAcceptRequiresFreshBranchAndForgeHistory(t *testing.T) {
	for _, variant := range []string{"fresh", "no grant", "branch only", "ambiguous", "unavailable", "incomplete", "ref race"} {
		t.Run(variant, func(t *testing.T) {
			f := withGitHub(t, "external", "merge")
			_, sealed := f.startAcceptFixture(t)
			base := testkit.Git(t, f.clone, "rev-parse", "main")
			switch variant {
			case "no grant":
				cfg := mustRead(t, f.ConfigPath())
				fixtureFile(t, f.ConfigPath(), strings.Replace(cfg, `actions = ["land", "discard"]`, `actions = ["discard"]`, 1), 0o600)
			case "branch only":
				testkit.Git(t, f.clone, "push", "-q", "origin", base+":"+attemptRef)
			case "ambiguous":
				f.externalPR(t, sealed, "main")
				f.gh(t, "pr", "create", "--repo", f.origin, "--head", attemptHead, "--base", "main", "--title", "Other PR")
				f.editPRs(t, func(prs []map[string]any) []map[string]any {
					for _, pr := range prs {
						pr["state"] = "CLOSED"
					}
					return prs
				})
				testkit.Git(t, f.clone, "push", "-q", "origin", ":"+attemptRef)
			case "unavailable", "incomplete":
				f.forgeFlag(t, "list-"+variant, "")
			case "ref race":
				fixtureFile(t, filepath.Join(f.clone, ".git", "hooks", "pre-push"), "#!/bin/sh\ngit --git-dir='"+f.origin+"' update-ref '"+attemptRef+"' '"+base+"'\n", 0o700)
			}
			writes := f.countWrites(t)
			result := f.Run("", "task", "accept", "t_1")
			if variant == "fresh" {
				writes(attemptRef, "create")
				if result.Code != 0 {
					t.Fatalf("fresh publication: %+v", result)
				}
				return
			}
			wantReceive := ""
			if variant == "ref race" {
				wantReceive = strings.TrimSpace(mustReadIfExists(filepath.Join(f.Home, "received")))
				if wantReceive != "" && wantReceive != attemptRef {
					t.Errorf("unexpected ref sent to receive-pack: %s", wantReceive)
				}
				if got := testkit.Git(t, f.clone, "ls-remote", "origin", attemptRef); got != base+"\t"+attemptRef {
					t.Errorf("competing ref was overwritten: %q", got)
				}
			}
			writes(wantReceive, "")
			kind := "landing_failed"
			if variant == "no grant" {
				kind = "not_granted"
			}
			result.Refusal(t, kind)
		})
	}
}

func TestAcceptRefusesSameSHARefRace(t *testing.T) {
	f := withGitHub(t, "external", "merge")
	_, sealed := f.startAcceptFixture(t)
	testkit.Git(t, f.origin, "fetch", "--no-write-fetch-head", f.clone, sealed)
	receivePack := filepath.Join(f.Home, "race-receive-pack")
	fixtureFile(t, receivePack, "#!/bin/sh\nset -eu\ngit --git-dir=\"$1\" update-ref '"+attemptRef+"' '"+sealed+"' ''\nexec git-receive-pack \"$@\"\n", 0o700)
	testkit.Git(t, f.clone, "config", "remote.origin.receivepack", "'"+receivePack+"'")
	writes := f.countWrites(t)
	result := f.Run("", "task", "accept", "t_1")
	writes("", "")
	if got := testkit.Git(t, f.clone, "ls-remote", "origin", attemptRef); got != sealed+"\t"+attemptRef {
		t.Fatalf("competing actor did not create the ref at the sealed SHA: %q", got)
	}
	if refused := result.Refusal(t, "landing_failed"); !strings.Contains(refused["message"].(string), "push did not create") {
		t.Fatal(refused)
	}
}

func TestAcceptDoesNotRetryInterruptedPublication(t *testing.T) {
	f := withGitHub(t, "external", "merge")
	f.startAcceptFixture(t)
	f.forgeFlag(t, "create-unavailable", "")
	writes := f.countWrites(t)
	f.Refused("landing_failed", "task", "accept", "t_1")
	writes(attemptRef, "create")
	testkit.Git(t, f.clone, "push", "-q", "origin", ":"+attemptRef)
	for _, file := range []string{filepath.Join(f.Home, ".fakegh", "create-unavailable"), filepath.Join(f.Home, "received")} {
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}
	writes = f.countWrites(t)
	f.Refused("landing_failed", "task", "accept", "t_1")
	writes("", "")
}

func TestAcceptNeverMergesUnmanagedPullRequests(t *testing.T) {
	for _, variant := range []string{"unrecorded", "legacy record", "external mode"} {
		t.Run(variant, func(t *testing.T) {
			mode := "shephrd"
			if variant == "external mode" {
				mode = "external"
			}
			f := withGitHub(t, mode, "merge")
			_, sealed := f.startAcceptFixture(t)
			if variant == "external mode" {
				f.OK("task", "accept", "t_1")
				cfg := mustRead(t, f.ConfigPath())
				fixtureFile(t, f.ConfigPath(), strings.Replace(cfg, `merge = "external"`, `merge = "shephrd"`, 1), 0o600)
			} else {
				f.externalPR(t, sealed, "main")
				if variant == "legacy record" {
					_, err := f.database(t).Exec(`INSERT INTO landings(task, artifact, mode, outcome, pull_request, detail, time) SELECT task, id, 'pull_request', 'published', '1', 'https://example.test/pull/1', sealed_at FROM artifacts`)
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			writes := f.countWrites(t)
			if variant == "unrecorded" {
				f.Refused("landing_failed", "task", "accept", "t_1")
			} else if out := f.OK("task", "accept", "t_1"); out["pending"] == nil {
				t.Fatalf("expected read-only status with an explanation: %v", out)
			}
			writes("", "")
		})
	}
}
