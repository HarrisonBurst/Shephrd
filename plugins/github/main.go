// Command shephrd-github is Shephrd's GitHub forge provider. It opens,
// merges, observes and retargets pull requests with the gh CLI; Shephrd
// itself pushes the branches and proves every merge.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strings"
)

type request struct {
	Kind   string `json:"kind"`
	Plugin struct {
		Options map[string]any `json:"options"`
	} `json:"plugin"`
	Body json.RawMessage `json:"body"`
}

type forgeRequest struct {
	Operation string `json:"operation"`
	Repo      struct {
		Remote string `json:"remote"`
	} `json:"repo"`
	Branch        string `json:"branch"`
	Target        string `json:"target"`
	PullRequest   string `json:"pull_request"`
	Title         string `json:"title"`
	Body          string `json:"body"`
	TitleExplicit bool   `json:"title_explicit"`
	BodyExplicit  bool   `json:"body_explicit"`
	Draft         bool   `json:"draft"`
	DraftExplicit bool   `json:"draft_explicit"`
	Historical    bool   `json:"historical"`
	Commit        string `json:"commit"`
	URL           string `json:"url"`
}

type response struct {
	Outcome     string `json:"outcome"`
	Reason      string `json:"reason,omitempty"`
	PullRequest string `json:"pull_request,omitempty"`
	URL         string `json:"url,omitempty"`
	State       string `json:"state,omitempty"`
	MergeCommit string `json:"merge_commit,omitempty"`
	Head        string `json:"head,omitempty"`
	Target      string `json:"target,omitempty"`
	RepoID      string `json:"repo_id,omitempty"`
	ReviewID    string `json:"review_id,omitempty"`
	ReviewedAt  string `json:"reviewed_at,omitempty"`
	MergedAt    string `json:"merged_at,omitempty"`
}

var githubRemote = regexp.MustCompile(`^(?:https://github\.com/|git@github\.com:|ssh://git@github\.com/)([A-Za-z0-9-]+)/([A-Za-z0-9_.-]+?)(\.git)?$`)
var prNumber = regexp.MustCompile(`^[1-9][0-9]*$`)

func main() {
	var req request
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		fmt.Fprintln(os.Stderr, "decode request:", err)
		os.Exit(2)
	}
	if req.Kind != "provide" {
		json.NewEncoder(os.Stdout).Encode(map[string]any{})
		return
	}
	var forge forgeRequest
	if err := json.Unmarshal(req.Body, &forge); err != nil {
		fmt.Fprintln(os.Stderr, "decode forge request:", err)
		os.Exit(2)
	}
	method, _ := req.Plugin.Options["merge_method"].(string)
	if method == "" {
		method = "merge"
	}
	resp, err := handle(forge, method)
	if err != nil {
		resp.Outcome, resp.Reason = "failed", err.Error()
	}
	json.NewEncoder(os.Stdout).Encode(resp)
}

func repoSlug(remote string) (string, error) {
	if m := githubRemote.FindStringSubmatch(remote); m != nil {
		return "github.com/" + m[1] + "/" + m[2], nil
	}
	if path.IsAbs(remote) {
		return remote, nil
	}
	return "", fmt.Errorf("cannot identify a GitHub repository from origin; check the repository remote")
}

func gh(args ...string) ([]byte, error) {
	cmd := exec.Command("gh", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("gh %s: %v: %s", args[1], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

type view struct {
	State             string `json:"state"`
	Title             string `json:"title"`
	Body              string `json:"body"`
	IsDraft           bool   `json:"isDraft"`
	Mergeable         string `json:"mergeable"`
	URL               string `json:"url"`
	HeadRefOid        string `json:"headRefOid"`
	BaseRefName       string `json:"baseRefName"`
	HeadRefName       string `json:"headRefName"`
	Number            int    `json:"number"`
	IsCrossRepository *bool  `json:"isCrossRepository"`
	MergeCommit       *struct {
		Oid string `json:"oid"`
	} `json:"mergeCommit"`
}

func viewPR(repo, number string) (view, error) {
	var v view
	out, err := gh("pr", "view", number, "--repo", repo, "--json", "state,title,body,isDraft,mergeable,url,headRefOid,baseRefName,mergeCommit,headRefName,number,isCrossRepository")
	if err != nil {
		return v, err
	}
	return v, json.Unmarshal(out, &v)
}

func checkFresh(repo, branch string) error {
	out, err := gh("pr", "list", "--repo", repo, "--head", branch, "--state", "all", "--limit", "1", "--json", "number,url")
	if err != nil {
		return err
	}
	var history []json.RawMessage
	if err := json.Unmarshal(out, &history); err != nil || history == nil {
		return fmt.Errorf("incomplete pull request history for %s; inspect the forge before publication", branch)
	}
	if len(history) != 0 {
		return fmt.Errorf("a pull request already exists or existed for %s; inspect the forge and use task verify for merged work", branch)
	}
	return nil
}

func inspectPR(repo string, req forgeRequest) (view, error) {
	if !prNumber.MatchString(req.PullRequest) || req.URL == "" {
		return view{}, fmt.Errorf("missing pull request identity; inspect the forge")
	}
	v, err := viewPR(repo, req.PullRequest)
	if err != nil {
		return v, err
	}
	if fmt.Sprint(v.Number) != req.PullRequest || v.URL != req.URL || v.HeadRefName != req.Branch || v.IsCrossRepository == nil || *v.IsCrossRepository {
		return v, fmt.Errorf("pull request %s does not match the recorded repository and attempt branch; inspect the forge", req.PullRequest)
	}
	return v, nil
}

func handle(req forgeRequest, method string) (response, error) {
	repo, err := repoSlug(req.Repo.Remote)
	if err != nil {
		return response{}, err
	}
	switch req.Operation {
	case "identify_pr":
		return identifyPR(repo, req)
	case "check_fresh":
		if err := checkFresh(repo, req.Branch); err != nil {
			return response{}, err
		}
		return response{Outcome: "ok", State: "fresh"}, nil
	case "create_pr":
		if req.PullRequest != "" || req.URL != "" {
			return response{}, fmt.Errorf("cannot create a pull request for an existing record")
		}
		if err := checkFresh(repo, req.Branch); err != nil {
			return response{}, err
		}
		args := []string{"pr", "create", "--repo", repo, "--head", req.Branch, "--base", req.Target, "--title", req.Title, "--body", req.Body}
		if req.Draft {
			args = append(args, "--draft")
		}
		out, err := gh(args...)
		if err != nil {
			return response{}, err
		}
		url := strings.TrimSpace(string(out))
		ref := path.Base(url)
		if !prNumber.MatchString(ref) {
			return response{}, fmt.Errorf("creation did not return a pull request URL; inspect the forge")
		}
		req.PullRequest, req.URL = ref, url
		created := response{State: "unverified", PullRequest: ref, URL: url}
		v, err := inspectPR(repo, req)
		if err != nil {
			return created, fmt.Errorf("pull request %s was created but could not be inspected: %w", url, err)
		}
		if v.State != "OPEN" || v.BaseRefName != req.Target || v.HeadRefOid != req.Commit {
			return created, fmt.Errorf("new pull request %s is not confirmed open on the published head and base; inspect the forge", url)
		}
		created.Outcome, created.State = "ok", "created"
		return created, nil
	case "inspect_pr":
		v, err := inspectPR(repo, req)
		if err != nil {
			return response{}, err
		}
		if v.State == "OPEN" && ((req.TitleExplicit && req.Title != v.Title) || (req.BodyExplicit && req.Body != v.Body) || (req.DraftExplicit && req.Draft != v.IsDraft)) {
			return response{}, fmt.Errorf("pull request %s already exists with different publication metadata; inspect it on the forge", req.PullRequest)
		}
		resp := response{Outcome: "ok", State: strings.ToLower(v.State), PullRequest: req.PullRequest, URL: v.URL, Head: v.HeadRefOid, Target: v.BaseRefName}
		if v.State == "MERGED" && v.MergeCommit != nil {
			resp.MergeCommit = v.MergeCommit.Oid
		}
		return resp, nil
	case "merge_created_pr":
		v, err := inspectPR(repo, req)
		if err != nil {
			return response{}, err
		}
		if v.State != "OPEN" || req.Commit == "" || v.HeadRefOid != req.Commit || req.Target == "" || v.BaseRefName != req.Target {
			return response{}, fmt.Errorf("pull request %s is not open on the authorized head and base; inspect it on the forge", req.PullRequest)
		}
		if v.IsDraft {
			return response{Outcome: "pending", Reason: "the pull request is a draft"}, nil
		}
		if v.Mergeable != "MERGEABLE" {
			return response{Outcome: "pending", Reason: "the pull request is " + strings.ToLower(v.Mergeable)}, nil
		}
		if _, err := gh("pr", "merge", req.PullRequest, "--repo", repo, "--"+method, "--match-head-commit", req.Commit); err != nil {
			return response{}, err
		}
		return response{Outcome: "ok", State: "merged"}, nil
	case "observe":
		v, err := viewPR(repo, req.PullRequest)
		if err != nil {
			return response{}, err
		}
		resp := response{Outcome: "ok", State: strings.ToLower(v.State), Head: v.HeadRefOid, URL: v.URL, PullRequest: req.PullRequest}
		if v.MergeCommit != nil {
			resp.MergeCommit = v.MergeCommit.Oid
		}
		return resp, nil
	case "retarget":
		if _, err := gh("pr", "edit", req.PullRequest, "--repo", repo, "--base", req.Target); err != nil {
			return response{}, err
		}
		return response{Outcome: "ok", PullRequest: req.PullRequest}, nil
	}
	return response{}, fmt.Errorf("unknown forge operation %q", req.Operation)
}
