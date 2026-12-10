package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"shephrd/internal/testkit"
)

func TestAcceptCanRetryAfterReadOnlyHostRefusal(t *testing.T) {
	for _, variant := range []string{"existing ref", "unavailable origin", "different push destination", "old host"} {
		t.Run(variant, func(t *testing.T) {
			f := withGitHub(t, "external", "merge")
			_, sealed := f.startAcceptFixture(t)
			removeCause := func() {}
			kind := "landing_failed"
			switch variant {
			case "existing ref":
				testkit.Git(t, f.origin, "update-ref", attemptRef, "refs/heads/main")
				removeCause = func() { testkit.Git(t, f.origin, "update-ref", "-d", attemptRef) }
			case "unavailable origin":
				removeCause = func() {
					if err := os.Rename(f.origin+".offline", f.origin); err != nil {
						t.Fatal(err)
					}
				}
			case "different push destination":
				other := filepath.Join(t.TempDir(), "other.git")
				testkit.Git(t, f.clone, "clone", "-q", "--bare", f.origin, other)
				fixtureFile(t, filepath.Join(other, "hooks", "pre-receive"), "#!/bin/sh\ntouch '"+filepath.Join(f.Home, "other-received")+"'\nexit 1\n", 0o700)
				testkit.Git(t, f.clone, "remote", "set-url", "--push", "origin", other)
				removeCause = func() {
					if _, err := os.Stat(filepath.Join(f.Home, "other-received")); !os.IsNotExist(err) {
						t.Fatalf("unexpected receive at the other destination: %v", err)
					}
					testkit.Git(t, f.clone, "config", "--unset", "remote.origin.pushurl")
				}
			case "old host":
				kind = "usage"
				removeCause = f.simulateOldPublicationHost(t)
			}
			writes := f.countWrites(t)
			if variant == "unavailable origin" {
				if err := os.Rename(f.origin, f.origin+".offline"); err != nil {
					t.Fatal(err)
				}
			}
			f.Refused(kind, "task", "accept", "t_1")
			removeCause()
			writes("", "")
			if strings.Contains(strings.Join(eventNames(f.Env, "t_1"), " "), "pull_request.publication_started") {
				t.Error("read-only refusal recorded publication intent")
			}
			f.OK("task", "accept", "t_1")
			writes(attemptRef, "create")
			if got := testkit.Git(t, f.clone, "ls-remote", "origin", attemptRef); got != sealed+"\t"+attemptRef {
				t.Fatalf("same-attempt publication did not create the sealed head: %q", got)
			}
		})
	}
}

func (f *forgeEnv) simulateOldPublicationHost(t *testing.T) func() {
	t.Helper()
	host := testkit.NewEnv(t)
	host.OK("init", "--host", "laptop", "--home", "me@workhorse")
	host.SetCLIPath()
	agent := filepath.Join(host.Home, "old-agent")
	fixtureFile(t, agent, `#!/bin/sh
case "$SSH_ORIGINAL_COMMAND" in
  *'"op":"check_create_branch"'*|*'"op":"create_branch"'*|*'"op":"check_update_branch"'*|*'"op":"update_branch"'*)
    printf '%s\n' '{"error":{"kind":"usage","message":"unknown host operation"}}'
    exit 0;;
  *'"op":"push_branch"'*)
    touch '`+filepath.Join(f.Home, "legacy-push")+`'
    exit 1;;
esac
exec '`+host.Bin+`' agent
`, 0o700)
	f.AppendConfig("[hosts.laptop]\nssh = \"me@laptop\"")
	f.InstallSSH(map[string]testkit.SSHTarget{"me@laptop": {Command: []string{agent}, Home: host.Home}})
	if _, err := f.database(t).Exec(`UPDATE repos SET host = 'laptop'`); err != nil {
		t.Fatal(err)
	}
	return func() {
		if _, err := os.Stat(filepath.Join(f.Home, "legacy-push")); !os.IsNotExist(err) {
			t.Fatalf("unexpected fallback to legacy push: %v", err)
		}
		f.InstallSSH(map[string]testkit.SSHTarget{"me@laptop": {Command: []string{host.Bin, "agent"}, Home: host.Home}})
	}
}

func TestAcceptCanPublishAfterLegacyFailedLanding(t *testing.T) {
	f := withGitHub(t, "external", "merge")
	f.startAcceptFixture(t)
	if _, err := f.database(t).Exec(`INSERT INTO landings(task, artifact, mode, outcome, detail, time)
		SELECT task, id, 'pull_request', 'failed', 'legacy failure', sealed_at FROM artifacts`); err != nil {
		t.Fatal(err)
	}
	writes := f.countWrites(t)
	f.OK("task", "accept", "t_1")
	writes(attemptRef, "create")
}

func TestAcceptRefusesOpenPRWithOlderHead(t *testing.T) {
	f := withGitHub(t, "external", "merge")
	f.Script(map[string][][]map[string]any{"t_1": {
		{{"work": "first change"}, {"report": []string{"result", "first seal"}}},
		{{"work": "review change"}, {"report": []string{"result", "review seal"}}},
	}})
	_, first := f.startAcceptFixture(t)
	f.OK("task", "accept", "t_1")
	stop := f.StartDaemon()
	f.OK("task", "send", "t_1", "Address review without pushing")
	f.Eventually("a different sealed head", func() bool {
		art, ok := f.OK("task", "show", "t_1")["artifact"].(map[string]any)
		return ok && art["commit"] != first
	})
	f.WaitState("t_1", "done")
	stop()
	writes := f.countWrites(t)
	r := f.Run("", "task", "accept", "t_1")
	writes("", "")
	if refused := r.Refusal(t, "landing_failed"); !strings.Contains(refused["message"].(string), "does not match the current sealed commit") {
		t.Fatal(refused)
	}
}

func TestAcceptPreservesUnverifiedCreationIdentity(t *testing.T) {
	for _, flag := range []string{"view-unavailable", "create-closed"} {
		t.Run(flag, func(t *testing.T) {
			f := withGitHub(t, "shephrd", "merge")
			f.startAcceptFixture(t)
			f.forgeFlag(t, flag, "")
			writes := f.countWrites(t)
			r := f.Run("", "task", "accept", "t_1")
			writes(attemptRef, "create")
			if refused := r.Refusal(t, "landing_failed"); !strings.Contains(refused["message"].(string), "https://example.test/pull/1") {
				t.Errorf("refusal lost the new PR identity: %v", refused)
			}
			shown := f.OK("task", "show", "t_1")
			if task := shown["task"].(map[string]any); task["milestone"] != nil && task["milestone"] != "" || len(shown["landings"].([]any)) != 0 {
				t.Fatalf("unverified creation recorded a milestone or landing: %v", shown)
			}
			var diagnostic map[string]any
			for _, item := range shown["events"].([]any) {
				if e := item.(map[string]any); e["name"] == "pull_request.creation_unverified" {
					diagnostic = e["data"].(map[string]any)
				}
			}
			if diagnostic["pull_request"] != "1" || diagnostic["url"] != "https://example.test/pull/1" {
				t.Errorf("missing durable diagnostic identity: %v", diagnostic)
			}
			if err := os.Remove(filepath.Join(f.Home, ".fakegh", flag)); err != nil {
				t.Fatal(err)
			}
			f.Refused("landing_failed", "task", "accept", "t_1")
			writes(attemptRef, "create")
			f.OK("task", "retry", "t_1")
			f.WaitState("t_1", "done")
			if art := f.OK("task", "show", "t_1")["artifact"].(map[string]any); art["attempt"] != float64(2) || art["branch"] != "shephrd/t_1/2" {
				t.Fatalf("expected a sealed result on the next attempt branch: %v", art)
			}
			r = f.Run("", "task", "accept", "t_1")
			writes(attemptRef, "create")
			if prs := f.pullRequests(t); len(prs) != 1 {
				t.Errorf("accept duplicated the PR: %v", prs)
			}
			r.Refusal(t, "landing_failed")
		})
	}
}
