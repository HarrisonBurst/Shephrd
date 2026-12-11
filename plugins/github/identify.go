package main

import (
	"encoding/json"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"
)

type pullDetails struct {
	Number      int        `json:"number"`
	URL         string     `json:"html_url"`
	State       string     `json:"state"`
	Merged      *bool      `json:"merged"`
	MergedAt    *time.Time `json:"merged_at"`
	MergeCommit string     `json:"merge_commit_sha"`
	Base        pullRef    `json:"base"`
	Head        pullRef    `json:"head"`
}

type pullRef struct {
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
	Repo struct {
		ID   int64  `json:"id"`
		Name string `json:"full_name"`
	} `json:"repo"`
}

func identifyPR(repo string, req forgeRequest) (response, error) {
	slug := strings.TrimPrefix(repo, "github.com/")
	prefix := "https://github.com/" + slug + "/pull/"
	if path.IsAbs(repo) {
		prefix = "https://example.test/pull/"
	}
	ref := req.PullRequest
	if !prNumber.MatchString(ref) {
		ref = path.Base(ref)
		if !strings.EqualFold(req.PullRequest, prefix+ref) || !prNumber.MatchString(ref) {
			return response{}, fmt.Errorf("supply the canonical PR URL or number in the registered origin repository")
		}
	}
	endpoint := "repos/" + slug + "/pulls/" + ref
	var pr pullDetails
	if err := readAPI(endpoint, &pr); err != nil {
		return response{}, err
	}
	if strconv.Itoa(pr.Number) != ref || !strings.EqualFold(pr.URL, prefix+ref) || (req.URL != "" && pr.URL != req.URL) || pr.Head.Ref != req.Branch ||
		pr.Base.Ref == "" || pr.Head.Repo.ID <= 0 || pr.Head.Repo.ID != pr.Base.Repo.ID ||
		!strings.EqualFold(pr.Base.Repo.Name, slug) || !strings.EqualFold(pr.Head.Repo.Name, slug) || pr.Merged == nil {
		return response{}, fmt.Errorf("PR %s does not match the canonical origin repository and attempt ref", ref)
	}
	out, err := gh("pr", "list", "--repo", repo, "--head", req.Branch, "--state", "all", "--limit", "2", "--json", "number,url")
	if err != nil {
		return response{}, err
	}
	var candidates []struct {
		Number int    `json:"number"`
		URL    string `json:"url"`
	}
	if err := json.Unmarshal(out, &candidates); err != nil || len(candidates) != 1 || candidates[0].Number != pr.Number || candidates[0].URL != pr.URL {
		return response{}, fmt.Errorf("attempt ref does not have a unique matching PR")
	}
	resp := response{Outcome: "ok", State: pr.State, PullRequest: ref, URL: pr.URL, Head: pr.Head.SHA, Target: pr.Base.Ref, RepoID: strconv.FormatInt(pr.Base.Repo.ID, 10)}
	if *pr.Merged && pr.State == "closed" && pr.MergedAt != nil && !pr.MergedAt.IsZero() {
		resp.State, resp.MergeCommit, resp.MergedAt = "merged", pr.MergeCommit, pr.MergedAt.Format(time.RFC3339Nano)
		if req.Historical {
			var reviews []struct {
				ID          int64     `json:"id"`
				Commit      string    `json:"commit_id"`
				State       string    `json:"state"`
				SubmittedAt time.Time `json:"submitted_at"`
			}
			if err := readAPI(endpoint+"/reviews?per_page=100", &reviews); err != nil {
				return response{}, err
			}
			for _, review := range reviews {
				if review.ID > 0 && review.Commit == resp.Head && !review.SubmittedAt.IsZero() && review.SubmittedAt.Before(*pr.MergedAt) {
					switch review.State {
					case "APPROVED", "CHANGES_REQUESTED", "COMMENTED", "DISMISSED":
						resp.ReviewID, resp.ReviewedAt = strconv.FormatInt(review.ID, 10), review.SubmittedAt.Format(time.RFC3339Nano)
						return resp, nil
					}
				}
			}
		}
	} else if *pr.Merged || pr.MergedAt != nil {
		return response{}, fmt.Errorf("PR %s has inconsistent merge state", ref)
	}
	return resp, nil
}

func readAPI(endpoint string, result any) error {
	out, err := gh("api", "--hostname", "github.com", endpoint)
	if err != nil {
		return err
	}
	return json.Unmarshal(out, result)
}
