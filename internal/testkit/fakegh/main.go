// Command fakegh stands in for the gh CLI in tests. Pull requests live in
// $HOME/.fakegh/prs.json; --repo names a bare repository on disk, which
// merges really change. A file $HOME/.fakegh/blocked makes every pull
// request report itself not yet mergeable.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type pr struct {
	Number      int       `json:"number"`
	Repo        string    `json:"repo"`
	Head        string    `json:"head"`
	Base        string    `json:"base"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	IsDraft     bool      `json:"isDraft"`
	State       string    `json:"state"`
	MergeCommit string    `json:"merge_commit"`
	MergedHead  string    `json:"merged_head"`
	MergedAt    time.Time `json:"merged_at,omitempty"`
	BaseRepoID  int       `json:"base_repo_id,omitempty"`
	HeadRepoID  int       `json:"head_repo_id,omitempty"`
	APIHead     string    `json:"api_head,omitempty"`
	HeadReview  string    `json:"head_review,omitempty"`
}

var dir = filepath.Join(os.Getenv("HOME"), ".fakegh")

func main() {
	args := os.Args[1:]
	if len(args) == 4 && args[0] == "api" && args[1] == "--hostname" && args[2] == "github.com" {
		api(args[3])
		return
	}
	if len(args) < 2 || args[0] != "pr" {
		fail("fakegh supports pr commands only")
	}
	flags := map[string]string{}
	var positional []string
	for i := 2; i < len(args); i++ {
		if strings.HasPrefix(args[i], "--") {
			name := strings.TrimPrefix(args[i], "--")
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
				flags[name] = args[i+1]
				i++
			} else {
				flags[name] = "true"
			}
			continue
		}
		positional = append(positional, args[i])
	}
	prs := load()
	if args[1] == "create" || args[1] == "edit" || args[1] == "merge" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			fail(err.Error())
		}
		log, err := os.OpenFile(filepath.Join(dir, "mutations"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			fail(err.Error())
		}
		fmt.Fprintln(log, args[1])
		log.Close()
	}
	find := func() *pr {
		n, _ := strconv.Atoi(positional[0])
		for i := range prs {
			if prs[i].Number == n && prs[i].Repo == flags["repo"] {
				return &prs[i]
			}
		}
		fail("no pull request " + positional[0])
		return nil
	}
	switch args[1] {
	case "list":
		if _, err := os.Stat(filepath.Join(dir, "list-unavailable")); err == nil {
			fail("pull request history unavailable")
		}
		if _, err := os.Stat(filepath.Join(dir, "list-incomplete")); err == nil {
			fmt.Println("null")
			return
		}
		out := []map[string]any{}
		for i, p := range prs {
			if p.Repo == flags["repo"] && p.Head == flags["head"] && (flags["state"] == "all" || p.State == "OPEN") && (flags["base"] == "" || p.Base == flags["base"]) {
				out = append(out, map[string]any{"number": p.Number, "url": url(p)})
				if _, err := os.Stat(filepath.Join(dir, "list-race-merge")); err == nil && p.State == "OPEN" {
					prs[i].MergedHead = git(p.Repo, "rev-parse", "refs/heads/"+p.Head)
					prs[i].MergeCommit = merge(p, map[string]string{"squash": "true"})
					prs[i].State = "MERGED"
					save(prs)
				}
			}
		}
		json.NewEncoder(os.Stdout).Encode(out)
	case "create":
		if _, err := os.Stat(filepath.Join(dir, "create-unavailable")); err == nil {
			fail("pull request creation unavailable")
		}
		checkBase(flags["repo"], flags["base"])
		p := pr{Number: len(prs) + 1, Repo: flags["repo"], Head: flags["head"], Base: flags["base"], Title: flags["title"], Body: flags["body"], IsDraft: flags["draft"] == "true", State: "OPEN"}
		if _, err := os.Stat(filepath.Join(dir, "create-closed")); err == nil {
			p.State = "CLOSED"
		}
		prs = append(prs, p)
		save(prs)
		fmt.Println(url(p))
	case "view":
		if _, err := os.Stat(filepath.Join(dir, "view-unavailable")); err == nil {
			fail("pull request inspection unavailable")
		}
		p := find()
		mergeable := "MERGEABLE"
		if _, err := os.Stat(filepath.Join(dir, "blocked")); err == nil {
			mergeable = "BLOCKED"
		}
		head := p.MergedHead
		if p.State != "MERGED" && head == "" {
			head = git(p.Repo, "rev-parse", "refs/heads/"+p.Head)
		}
		out := map[string]any{"state": p.State, "title": p.Title, "body": p.Body, "isDraft": p.IsDraft, "mergeable": mergeable, "url": url(*p), "baseRefName": p.Base,
			"headRefOid": head, "headRefName": p.Head, "number": p.Number, "isCrossRepository": false}
		if p.MergeCommit != "" {
			out["mergeCommit"] = map[string]string{"oid": p.MergeCommit}
		}
		json.NewEncoder(os.Stdout).Encode(out)
	case "edit":
		p := find()
		checkBase(p.Repo, flags["base"])
		p.Base = flags["base"]
		save(prs)
	case "merge":
		p := find()
		if p.IsDraft {
			fail("draft pull request cannot merge")
		}
		p.MergedHead = git(p.Repo, "rev-parse", "refs/heads/"+p.Head)
		if expected := flags["match-head-commit"]; expected != "" && expected != p.MergedHead {
			fail("pull request head changed")
		}
		p.MergeCommit = merge(*p, flags)
		p.State, p.MergedAt = "MERGED", time.Now().UTC()
		save(prs)
	default:
		fail("unsupported pr command " + args[1])
	}
}

// merge merges a pull request into its base in the bare repository, the
// way GitHub would for the chosen method.
func merge(p pr, flags map[string]string) string {
	work, err := os.MkdirTemp("", "fakegh-merge-")
	if err != nil {
		fail(err.Error())
	}
	defer os.RemoveAll(work)
	git(work, "clone", "-q", p.Repo, "clone")
	clone := filepath.Join(work, "clone")
	git(clone, "checkout", "-q", p.Base)
	switch {
	case flags["squash"] == "true":
		git(clone, "merge", "-q", "--squash", "origin/"+p.Head)
		git(clone, "commit", "-q", "-m", p.Title+" (#"+strconv.Itoa(p.Number)+")")
	case flags["rebase"] == "true":
		base := git(clone, "merge-base", "origin/"+p.Base, "origin/"+p.Head)
		git(clone, "checkout", "-q", "-B", "replay", "origin/"+p.Head)
		git(clone, "rebase", "-q", "--force-rebase", "--onto", "origin/"+p.Base, base)
	default:
		git(clone, "merge", "-q", "--no-ff", "-m", "Merge pull request #"+strconv.Itoa(p.Number), "origin/"+p.Head)
	}
	if flags["rebase"] == "true" {
		git(clone, "push", "-q", "origin", "HEAD:refs/heads/"+p.Base)
	} else {
		git(clone, "push", "-q", "origin", p.Base)
	}
	return git(clone, "rev-parse", "HEAD")
}

func api(endpoint string) {
	for _, p := range load() {
		prefix := "repos/" + p.Repo + "/pulls/" + strconv.Itoa(p.Number)
		if endpoint == prefix+"/reviews?per_page=100" {
			reviews := []map[string]any{}
			if p.HeadReview != "" {
				reviews = append(reviews, map[string]any{"id": 123, "commit_id": p.HeadReview, "state": "APPROVED", "submitted_at": p.MergedAt.Add(-time.Millisecond)})
			}
			json.NewEncoder(os.Stdout).Encode(reviews)
			return
		}
		if endpoint != prefix {
			continue
		}
		baseID, headID := p.BaseRepoID, p.HeadRepoID
		if baseID == 0 {
			baseID = 1
		}
		if headID == 0 {
			headID = 1
		}
		state, head := strings.ToLower(p.State), p.APIHead
		var mergedAt *time.Time
		if state == "merged" {
			state, mergedAt = "closed", &p.MergedAt
			if head == "" {
				head = p.MergedHead
			}
		} else if head == "" {
			head = git(p.Repo, "rev-parse", "refs/heads/"+p.Head)
		}
		ref := func(name, sha string, id int) map[string]any {
			return map[string]any{"ref": name, "sha": sha, "repo": map[string]any{"id": id, "full_name": p.Repo}}
		}
		json.NewEncoder(os.Stdout).Encode(map[string]any{"number": p.Number, "html_url": url(p), "state": state, "merged": mergedAt != nil,
			"merged_at": mergedAt, "merge_commit_sha": p.MergeCommit, "base": ref(p.Base, "", baseID), "head": ref(p.Head, head, headID)})
		return
	}
	fail("unknown API endpoint " + endpoint)
}

func git(dir string, args ...string) string {
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=GitHub", "-c", "user.email=gh@example.test", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		fail(fmt.Sprintf("git %v: %v: %s", args, err, out))
	}
	return strings.TrimSpace(string(out))
}

func checkBase(repo, base string) {
	cmd := exec.Command("git", "--git-dir", repo, "show-ref", "--verify", "--quiet", "refs/heads/"+base)
	if cmd.Run() != nil {
		fail("Proposed base branch was not found: " + base)
	}
}

func url(p pr) string {
	return "https://example.test/pull/" + strconv.Itoa(p.Number)
}

func load() []pr {
	var prs []pr
	body, _ := os.ReadFile(filepath.Join(dir, "prs.json"))
	json.Unmarshal(body, &prs)
	return prs
}

func save(prs []pr) {
	os.MkdirAll(dir, 0o700)
	body, _ := json.Marshal(prs)
	os.WriteFile(filepath.Join(dir, "prs.json"), body, 0o600)
}

func fail(message string) {
	fmt.Fprintln(os.Stderr, message)
	os.Exit(1)
}
