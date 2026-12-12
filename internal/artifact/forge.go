package artifact

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"

	"shephrd/internal/config"
	"shephrd/internal/coord"
	"shephrd/internal/execution"
	"shephrd/internal/fault"
	"shephrd/internal/plugin"
	"shephrd/internal/store"
)

type ForgeRequest struct {
	Operation     string    `json:"operation"`
	Repo          ForgeRepo `json:"repo"`
	Branch        string    `json:"branch"`
	Target        string    `json:"target,omitempty"`
	Commit        string    `json:"commit"`
	PullRequest   string    `json:"pull_request,omitempty"`
	Title         string    `json:"title,omitempty"`
	Body          string    `json:"body,omitempty"`
	TitleExplicit bool      `json:"title_explicit,omitempty"`
	BodyExplicit  bool      `json:"body_explicit,omitempty"`
	Draft         bool      `json:"draft,omitempty"`
	DraftExplicit bool      `json:"draft_explicit,omitempty"`
	Historical    bool      `json:"historical,omitempty"`
	URL           string    `json:"url,omitempty"`
	Task          string    `json:"task"`
}

type ForgeRepo struct {
	Name   string `json:"name"`
	Remote string `json:"remote"`
}

type ForgeResponse struct {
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

type PullRequest struct {
	Ref    string `json:"ref"`
	URL    string `json:"url,omitempty"`
	Target string `json:"target"`
	State  string `json:"state"`
}

// Forges calls the forge provider a repository's landing names.
func Forges(reg *plugin.Registry, getenv config.Getenv) func(context.Context, string, ForgeRequest) (ForgeResponse, error) {
	return func(ctx context.Context, name string, req ForgeRequest) (ForgeResponse, error) {
		provider := reg.Provider("forge", name)
		if provider == nil {
			return ForgeResponse{}, fault.New("plugin_failed", "forge %q is not a declared plugin providing forge", name)
		}
		out, err := reg.Call(ctx, provider, plugin.Call{Kind: "provide", Type: "forge", Body: req, Getenv: getenv})
		if err != nil {
			return ForgeResponse{}, fault.New("plugin_failed", "forge %s: %v", name, err)
		}
		var resp ForgeResponse
		if err := json.Unmarshal(out, &resp); err != nil {
			return ForgeResponse{}, fault.New("plugin_failed", "forge %s answered invalidly: %v", name, err)
		}
		return resp, nil
	}
}

// forge calls the repository's forge provider, naming the repository by
// its origin, read on the repository's host.
func (s *Service) forge(ctx context.Context, landing config.Landing, t *coord.Task, req ForgeRequest) (*ForgeResponse, error) {
	if req.Repo.Remote == "" {
		repo, _, host, err := s.repo(t)
		if err != nil {
			return nil, err
		}
		var remote execution.PushResponse
		if err := host.Call(ctx, "remote_url", execution.PushRequest{Repo: repo}, &remote); err != nil {
			return nil, err
		}
		req.Repo.Remote = remote.Remote
	}
	req.Repo.Name, req.Task = t.Repo, t.Ref
	resp, err := s.Forge(ctx, landing.Forge, req)
	if err != nil {
		return nil, err
	}
	switch resp.Outcome {
	case "ok", "pending":
		return &resp, nil
	case "failed":
		return &resp, fault.New("landing_failed", "forge %s could not %s: %s", landing.Forge, req.Operation, resp.Reason)
	}
	return nil, fault.New("plugin_failed", "forge %s answered %s with outcome %q", landing.Forge, req.Operation, resp.Outcome)
}

func pullRequest(q coord.Querier, task, artifact int64) (ref, url string, err error) {
	err = q.QueryRow(`SELECT pull_request, detail FROM landings WHERE task = ? AND (? = 0 OR artifact = ?) AND mode = 'pull_request' AND outcome = 'published' AND pull_request != '' ORDER BY id DESC LIMIT 1`, task, artifact, artifact).Scan(&ref, &url)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return ref, url, err
}

func (s *Service) stackedTarget(ctx context.Context, t *coord.Task, landing config.Landing, branch string) (string, error) {
	a, err := coord.LoadAttempt(s.DB, t.ID, t.Attempt)
	if err != nil || a.StackedOn == 0 {
		return branch, err
	}
	dep, err := coord.Load(s.DB, a.StackedOn)
	if err != nil {
		return "", err
	}
	if dep.Milestone == "merged" {
		return branch, nil
	}
	if dep.State != "done" || dep.Milestone != "published" || dep.ArtifactID == 0 {
		return "", fault.New("not_proven", "stacked dependency %s has no current published artifact", dep.Ref)
	}
	art, err := Load(s.DB, dep.ArtifactID)
	if err != nil {
		return "", err
	}
	if a.Base != art.Commit {
		return "", fault.New("not_proven", "stacked dependency %s has changed since %s started", dep.Ref, t.Ref)
	}
	var pinned int64
	if err := s.DB.QueryRow(`SELECT artifact FROM attempt_inputs WHERE task = ? AND attempt = ? AND dependency = ?`, t.ID, a.N, dep.ID).Scan(&pinned); err != nil {
		return "", err
	}
	if pinned != art.ID {
		return "", fault.New("not_proven", "stacked dependency %s no longer matches %s's pinned input", dep.Ref, t.Ref)
	}
	ref, url, err := pullRequest(s.DB, dep.ID, art.ID)
	if err != nil {
		return "", err
	}
	if ref == "" || url == "" {
		return "", fault.New("not_proven", "stacked dependency %s has no recorded pull request", dep.Ref)
	}
	observed, err := s.forge(ctx, landing, dep, ForgeRequest{Operation: "observe", Branch: art.Branch, Commit: art.Commit, PullRequest: ref})
	if err != nil {
		return "", fault.New("not_proven", "stacked dependency %s cannot be read: %v", dep.Ref, err)
	}
	if observed.PullRequest != ref || observed.URL != url {
		return "", fault.New("not_proven", "stacked dependency %s has no matching pull request", dep.Ref)
	}
	if observed.State == "open" && observed.Head == art.Commit {
		repo, _, host, err := s.repo(dep)
		if err != nil {
			return "", err
		}
		var remote struct {
			Tip string `json:"tip"`
		}
		if err := host.Call(ctx, "branch_tip", execution.TipRequest{Repo: repo, Branch: art.Branch}, &remote); err != nil || remote.Tip != art.Commit {
			return "", fault.New("not_proven", "stacked dependency %s has no matching live branch", dep.Ref)
		}
		return art.Branch, nil
	}
	if observed.State != "merged" {
		return "", fault.New("not_proven", "stacked dependency %s has no matching open or merged pull request", dep.Ref)
	}
	parent, err := coord.LoadAttempt(s.DB, dep.ID, art.Attempt)
	if err != nil {
		return "", err
	}
	if parent.StackedOn != 0 || parent.Base != art.Base || dep.RepoID != t.RepoID {
		return "", fault.New("not_proven", "stacked dependency %s has no proved default-branch base", dep.Ref)
	}
	_, _, _, _, err = s.recordedMerge(ctx, dep, art, landing, &PullRequest{Ref: ref, URL: url})
	if err != nil {
		return "", err
	}
	return branch, nil
}

func (s *Service) deliverPullRequest(ctx context.Context, c coord.Caller, t *coord.Task, art *Artifact, landing config.Landing, grant string, options PublishOptions) (*Delivered, error) {
	attempt, err := coord.LoadAttempt(s.DB, t.ID, t.Attempt)
	if err != nil {
		return nil, err
	}
	if art.Attempt != t.Attempt || art.Branch == "" || art.Branch != attempt.Branch {
		return nil, fault.New("landing_failed", "the sealed result does not match the current attempt branch").WithNext("task", "show", t.Ref)
	}
	repo, branch, host, err := s.repo(t)
	if err != nil {
		return nil, err
	}
	var remote execution.PushResponse
	if err := host.Call(ctx, "remote_url", execution.PushRequest{Repo: repo}, &remote); err != nil {
		return nil, err
	}
	if remote.Remote == "" {
		return nil, fault.New("landing_failed", "repository %s has no origin", t.Repo)
	}
	req := ForgeRequest{Repo: ForgeRepo{Remote: remote.Remote}, Branch: art.Branch, Commit: art.Commit,
		Title: t.Ref + ": " + t.Title, Body: art.Text, Draft: options.Draft, DraftExplicit: options.DraftExplicit}
	if options.Title != nil {
		req.Title, req.TitleExplicit = *options.Title, true
	}
	if options.Body != nil {
		req.Body, req.BodyExplicit = *options.Body, true
	}
	req.PullRequest, req.URL, err = pullRequest(s.DB, t.ID, 0)
	if err != nil {
		return nil, err
	}
	if req.PullRequest != "" {
		return s.existingPullRequest(ctx, c, t, art, landing, grant, branch, req)
	}
	if err := checkFirstPublication(s.DB, t, art); err != nil {
		return nil, err
	}
	target, err := s.stackedTarget(ctx, t, landing, branch)
	if err != nil {
		return nil, err
	}
	req.Operation = "check_fresh"
	fresh, err := s.forge(ctx, landing, t, req)
	if err != nil {
		return nil, err
	}
	if fresh.Outcome != "ok" || fresh.State != "fresh" || fresh.PullRequest != "" || fresh.URL != "" {
		return nil, fault.New("landing_failed", "forge %s did not establish fresh pull request history for %s", landing.Forge, art.Branch)
	}
	push := execution.CreateBranchRequest{Repo: repo, Remote: remote.Remote, Branch: art.Branch, Commit: art.Commit}
	var preflight execution.StateResponse
	if err := host.Call(ctx, "check_create_branch", push, &preflight); err != nil {
		return nil, err
	}
	if preflight.State != "fresh" {
		return nil, fault.New("landing_failed", "repository host did not confirm that it can create %s safely", art.Branch)
	}
	err = s.DB.Write(ctx, func(tx *store.Tx) error {
		current, err := coord.Load(tx, t.ID)
		if err != nil {
			return err
		}
		if current.Revision != t.Revision {
			return fault.New("landing_failed", "%s changed during publication preflight; inspect its current result", t.Ref).WithNext("task", "show", t.Ref)
		}
		if err := checkFirstPublication(tx, current, art); err != nil {
			return err
		}
		_, err = tx.Emit("pull_request.publication_started", c.String(), t.ID, art.Attempt, 0, map[string]string{
			"artifact": art.Ref, "branch": art.Branch, "target": target,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := host.Call(ctx, "create_branch", push, nil); err != nil {
		return nil, err
	}
	req.Operation, req.Target = "create_pr", target
	published, err := s.forge(ctx, landing, t, req)
	if err != nil {
		if published != nil && published.State == "unverified" && published.PullRequest != "" && published.URL != "" {
			writeErr := s.DB.Write(ctx, func(tx *store.Tx) error {
				_, err := tx.Emit("pull_request.creation_unverified", c.String(), t.ID, art.Attempt, 0, map[string]string{
					"artifact": art.Ref, "branch": art.Branch, "target": target, "pull_request": published.PullRequest, "url": published.URL,
				})
				return err
			})
			if writeErr != nil {
				return nil, fault.New("landing_failed", "%v; could not record the unverified pull request identity: %v", err, writeErr)
			}
			return nil, fault.As(err).WithNext("task", "show", t.Ref)
		}
		return nil, err
	}
	if published.Outcome != "ok" || published.State != "created" || published.PullRequest == "" || published.URL == "" {
		return nil, fault.New("landing_failed", "forge %s did not identify a newly created pull request; inspect the forge before proceeding", landing.Forge)
	}
	pr := &PullRequest{Ref: published.PullRequest, URL: published.URL, Target: target, State: "open"}
	err = s.DB.Write(ctx, func(tx *store.Tx) error {
		t, err := coord.Load(tx, t.ID)
		if err != nil {
			return err
		}
		if t.State != "done" || t.ArtifactID != art.ID || t.Attempt != art.Attempt {
			return fault.New("landing_failed", "%s changed during first publication; inspect the branch and forge", t.Ref)
		}
		if err := RecordUse(tx, grant, "land", t, c); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO landings (task, artifact, mode, outcome, pull_request, detail, time, effective_base) VALUES (?, ?, ?, 'published', ?, ?, ?, ?)`,
			t.ID, art.ID, landing.Mode, pr.Ref, pr.URL, store.Timestamp(tx.Now), target); err != nil {
			return err
		}
		if _, err := tx.Emit("land.attempted", c.String(), t.ID, art.Attempt, 0, map[string]any{
			"task": t.Ref, "commit": art.Commit, "mode": landing.Mode, "outcome": "published",
		}); err != nil {
			return err
		}
		if _, err := tx.Emit("task.published", c.String(), t.ID, 0, 0, map[string]any{
			"task": t.Ref, "artifact": art.Ref, "branch": art.Branch, "pull_request": pr.Ref, "url": pr.URL, "target": target,
			"merge_mode": landing.Merge, "forge": landing.Forge, "remote_fingerprint": remoteFingerprint(remote.Remote),
		}); err != nil {
			return err
		}
		return coord.SetMilestone(tx, t, "published", false)
	})
	if err != nil {
		return nil, err
	}
	if landing.Merge == "shephrd" {
		return s.mergePullRequest(ctx, c, t, art, landing, pr, req.Repo)
	}
	t, err = coord.Load(s.DB, t.ID)
	return &Delivered{Task: t, Artifact: art, PullRequest: pr, Released: []string{}, Retained: []string{}}, err
}

func remoteFingerprint(remote string) string {
	digest := sha256.Sum256([]byte(remote))
	return hex.EncodeToString(digest[:])
}

func checkFirstPublication(q coord.Querier, t *coord.Task, art *Artifact) error {
	var seen bool
	err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM landings WHERE task = ? AND mode = 'pull_request' AND (outcome != 'failed' OR pull_request != ''))
		OR EXISTS(SELECT 1 FROM events WHERE task = ? AND name IN ('pull_request.creation_unverified', 'pull_request.registered'))
		OR EXISTS(SELECT 1 FROM events WHERE task = ? AND attempt = ? AND name = 'pull_request.publication_started')`,
		t.ID, t.ID, t.ID, art.Attempt).Scan(&seen)
	if err != nil {
		return err
	}
	if seen || t.Milestone != "" {
		return fault.New("landing_failed", "previous publication or an interrupted attempt exists for %s; inspect its branch and pull request without republishing", t.Ref).
			WithNext("task", "show", t.Ref)
	}
	return nil
}

func (s *Service) existingPullRequest(ctx context.Context, c coord.Caller, t *coord.Task, art *Artifact, landing config.Landing, grant, branch string, req ForgeRequest) (*Delivered, error) {
	req.Operation = "inspect_pr"
	observed, err := s.forge(ctx, landing, t, req)
	if err != nil {
		return nil, err
	}
	if observed.Outcome != "ok" || observed.PullRequest != req.PullRequest || observed.URL != req.URL || req.URL == "" {
		return nil, fault.New("landing_failed", "forge did not confirm recorded pull request %s; inspect it before proceeding", req.PullRequest)
	}
	if observed.State == "merged" {
		return nil, fault.New("landing_failed", "pull request %s is already merged; use task verify instead of accept", observed.URL).WithNext("task", "verify", t.Ref)
	}
	if observed.State != "open" || observed.Head == "" || observed.Target == "" {
		return nil, fault.New("landing_failed", "pull request %s is not confirmed open; inspect it on the forge", observed.URL)
	}
	if observed.Head != art.Commit {
		return nil, fault.New("landing_failed", "pull request %s does not match the current sealed commit; inspect its head on the forge", observed.URL)
	}
	pr := &PullRequest{Ref: observed.PullRequest, URL: observed.URL, Target: observed.Target, State: "open"}
	out := &Delivered{Task: t, Artifact: art, PullRequest: pr, Released: []string{}, Retained: []string{}}
	if landing.Merge != "shephrd" {
		return out, nil
	}
	var managed bool
	err = s.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE task = ? AND name IN ('task.published', 'pull_request.updated')
		AND json_extract(data, '$.artifact') = ? AND json_extract(data, '$.pull_request') = ?
		AND json_extract(data, '$.url') = ? AND json_extract(data, '$.merge_mode') = 'shephrd'
		AND json_extract(data, '$.forge') = ? AND json_extract(data, '$.remote_fingerprint') = ?)`,
		t.ID, art.Ref, pr.Ref, pr.URL, landing.Forge, remoteFingerprint(req.Repo.Remote)).Scan(&managed)
	if err != nil {
		return nil, err
	}
	if !managed {
		out.Pending = "no managed merge record for the current result; inspect the PR on the forge and verify after an authorized merge"
		return out, nil
	}
	target, err := s.stackedTarget(ctx, t, landing, branch)
	if err != nil {
		return nil, err
	}
	if observed.Target != target {
		return nil, fault.New("landing_failed", "pull request %s does not match the expected base; inspect it on the forge", pr.URL)
	}
	if err := s.DB.Write(ctx, func(tx *store.Tx) error {
		current, err := coord.Load(tx, t.ID)
		if err != nil {
			return err
		}
		if current.Revision != t.Revision {
			return fault.New("landing_failed", "%s changed while checking the pull request", t.Ref)
		}
		return RecordUse(tx, grant, "land", current, c)
	}); err != nil {
		return nil, err
	}
	return s.mergePullRequest(ctx, c, t, art, landing, pr, req.Repo)
}

func (s *Service) mergePullRequest(ctx context.Context, c coord.Caller, t *coord.Task, art *Artifact, landing config.Landing, pr *PullRequest, repo ForgeRepo) (*Delivered, error) {
	merged, err := s.forge(ctx, landing, t, ForgeRequest{
		Operation: "merge_created_pr", Repo: repo, Branch: art.Branch, Commit: art.Commit,
		PullRequest: pr.Ref, URL: pr.URL, Target: pr.Target,
	})
	if err != nil {
		return nil, err
	}
	if merged.Outcome == "pending" {
		t, err := coord.Load(s.DB, t.ID)
		pr.State = "awaiting_merge"
		return &Delivered{Task: t, Artifact: art, PullRequest: pr, Pending: merged.Reason, Released: []string{}, Retained: []string{}}, err
	}
	if merged.Outcome != "ok" || merged.State != "merged" {
		return nil, fault.New("landing_failed", "forge %s did not confirm the managed merge; inspect the PR", landing.Forge)
	}
	return s.provePullRequest(ctx, c, t, art, landing, pr, false)
}

func (s *Service) provePullRequest(ctx context.Context, c coord.Caller, t *coord.Task, art *Artifact, landing config.Landing, pr *PullRequest, wake bool) (*Delivered, error) {
	observed, delta, proof, source, err := s.recordedMerge(ctx, t, art, landing, pr)
	if err != nil {
		return nil, err
	}
	rewritten := proof == "recorded_merge"
	err = s.DB.Write(ctx, func(tx *store.Tx) error {
		t, err := coord.Load(tx, t.ID)
		if err != nil {
			return err
		}
		if err := requireUnregistered(tx, t.ID, art.Attempt); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO landings (task, artifact, mode, outcome, pull_request, merge_commit, proof, proof_source, detail, time, sealed_base, sealed_commit, premerge_parent, expected_tree, carrier_tree)
			VALUES (?, ?, ?, 'merged', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, t.ID, art.ID, landing.Mode, pr.Ref, observed.MergeCommit, proof, source, pr.URL, store.Timestamp(tx.Now), art.Base, art.Commit, delta.Premerge, delta.ExpectedTree, delta.CarrierTree); err != nil {
			return err
		}
		if _, err := tx.Emit("land.attempted", c.String(), t.ID, art.Attempt, 0, map[string]any{
			"task": t.Ref, "commit": art.Commit, "mode": landing.Mode, "outcome": "merged", "pull_request": pr.Ref,
		}); err != nil {
			return err
		}
		if rewritten {
			if err := stackedChanged(tx, c, t, "merged_rewritten"); err != nil {
				return err
			}
		}
		return s.close(tx, c, t, art, proof, source, wake)
	})
	if err != nil {
		return nil, err
	}
	_, branch, _, err := s.repo(t)
	if err != nil {
		return nil, err
	}
	s.retargetStacked(ctx, t, landing, branch)
	pr.State = "merged"
	out, err := s.finish(ctx, c, t.ID, &Delivered{Artifact: art, PullRequest: pr})
	return out, err
}

func (s *Service) recordedMerge(ctx context.Context, t *coord.Task, art *Artifact, landing config.Landing, pr *PullRequest) (*ForgeResponse, execution.DeltaProof, string, string, error) {
	var delta execution.DeltaProof
	observed, err := s.forge(ctx, landing, t, ForgeRequest{Operation: "observe", Branch: art.Branch, Commit: art.Commit, PullRequest: pr.Ref})
	if err != nil {
		return nil, delta, "", "", fault.New("not_proven", "pull request %s cannot be read: %v", pr.Ref, err).WithNext("task", "verify", t.Ref)
	}
	if observed.State != "merged" || observed.PullRequest != pr.Ref || observed.URL == "" || observed.URL != pr.URL {
		return nil, delta, "", "", fault.New("not_proven", "pull request %s has no matching merged record", pr.Ref).WithNext("task", "verify", t.Ref)
	}
	repo, branch, host, err := s.repo(t)
	if err != nil {
		return nil, delta, "", "", err
	}
	proof, source := "ancestry", "git"
	if !s.onBranch(ctx, host, repo, branch, art.Commit) {
		if observed.MergeCommit == "" {
			return nil, delta, "", "", fault.New("not_proven", "pull request %s has no merge carrier", pr.Ref)
		}
		if err := host.Call(ctx, "prove_delta", execution.DeltaRequest{
			Repo: repo, Branch: branch, Base: art.Base, Commit: art.Commit, Carrier: observed.MergeCommit,
		}, &delta); err != nil {
			return nil, delta, "", "", fault.New("not_proven", "pull request %s has no matching sealed delta: %v", pr.Ref, err).WithNext("task", "verify", t.Ref)
		}
		proof, source = "recorded_merge", "forge:"+landing.Forge
	}
	return observed, delta, proof, source, nil
}

func (s *Service) onBranch(ctx context.Context, host execution.Host, repo, branch, commit string) bool {
	var proof struct {
		Proven bool `json:"proven"`
	}
	return host.Call(ctx, "prove_ancestry", execution.AncestryRequest{Repo: repo, Branch: branch, Commit: commit}, &proof) == nil && proof.Proven
}

// retargetStacked moves the open pull requests stacked on a merged task
// onto the default branch.
func (s *Service) retargetStacked(ctx context.Context, t *coord.Task, landing config.Landing, branch string) {
	dependents, err := coord.Query(s.DB, `t.state != 'closed' AND t.id IN (SELECT task FROM attempts a WHERE a.stacked_on = ? AND a.n = (SELECT attempt FROM tasks WHERE id = a.task))`, t.ID)
	if err != nil {
		return
	}
	for _, d := range dependents {
		ref, _, err := pullRequest(s.DB, d.ID, d.ArtifactID)
		if err != nil || ref == "" || d.ArtifactID == 0 {
			continue
		}
		art, err := Load(s.DB, d.ArtifactID)
		if err != nil {
			continue
		}
		_, err = s.forge(ctx, landing, d, ForgeRequest{Operation: "retarget", Branch: art.Branch, Target: branch, Commit: art.Commit, PullRequest: ref})
		s.DB.Write(ctx, func(tx *store.Tx) error {
			_, werr := tx.Emit("pull_request.retargeted", "system", d.ID, 0, 0, map[string]any{"task": d.Ref, "pull_request": ref, "target": branch, "error": errString(err)})
			return werr
		})
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// stackedChanged tells the owner of every task whose current attempt was
// built on this task that the work under it changed.
func stackedChanged(tx *store.Tx, c coord.Caller, t *coord.Task, change string) error {
	dependents, err := coord.Query(tx, `t.state != 'closed' AND t.id IN (SELECT task FROM attempts a WHERE a.stacked_on = ? AND a.n = (SELECT attempt FROM tasks WHERE id = a.task))`, t.ID)
	if err != nil {
		return err
	}
	for _, d := range dependents {
		seq, err := tx.Emit("dependency.changed", c.String(), d.ID, 0, 0, map[string]string{"task": d.Ref, "dependency": t.Ref, "change": change})
		if err != nil {
			return err
		}
		if err := coord.WakeOwner(tx, d, seq); err != nil {
			return err
		}
	}
	return nil
}

// Sealed tells stacked dependents when their dependency seals a new commit.
func Sealed(tx *store.Tx, c coord.Caller, t *coord.Task, a *Artifact) error {
	if a.Kind != "code" {
		return nil
	}
	if t.Milestone == "published" {
		var published bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM landings WHERE task = ? AND mode = 'pull_request' AND outcome = 'published')`, t.ID).Scan(&published); err != nil {
			return err
		}
		if published {
			t.Milestone = ""
			if err := coord.Touch(tx, t, `milestone = ''`); err != nil {
				return err
			}
		}
	}
	return stackedChanged(tx, c, t, "new_commit")
}

// StackBase chooses a new attempt's base in a pull_request repository: the
// sealed commit of the one unmerged code dependency it waits on as
// published. Tasks waiting with --until merged never stack.
func StackBase(db *store.Store, cfg *config.Config) func(*coord.Task) (string, int64, error) {
	return func(t *coord.Task) (string, int64, error) {
		if cfg.Repos[t.Repo].Landing.Mode != "pull_request" {
			return "", 0, nil
		}
		deps, err := coord.Query(db, `t.deliverable = 'code' AND t.milestone = 'published' AND t.artifact IS NOT NULL
			AND t.id IN (SELECT dependency FROM dependencies WHERE task = ? AND until = 'published')`, t.ID)
		if err != nil || len(deps) == 0 {
			return "", 0, err
		}
		if len(deps) > 1 {
			return "", 0, fault.New("stacking_ambiguous", "%s waits on %d unmerged pull requests; a task stacks on one. Wait for the others with --until merged", t.Ref, len(deps))
		}
		art, err := Load(db, deps[0].ArtifactID)
		if err != nil {
			return "", 0, err
		}
		ref, _, err := pullRequest(db, deps[0].ID, art.ID)
		if err != nil {
			return "", 0, err
		}
		if ref == "" {
			return "", 0, fault.New("not_ready", "stacked dependency %s has no publication for its current seal", deps[0].Ref)
		}
		return art.Commit, deps[0].ID, nil
	}
}

type Landing struct {
	EffectiveBase  string `json:"effective_base,omitempty"`
	Mode           string `json:"mode"`
	Outcome        string `json:"outcome"`
	PullRequest    string `json:"pull_request,omitempty"`
	MergeCommit    string `json:"merge_commit,omitempty"`
	Proof          string `json:"proof,omitempty"`
	Source         string `json:"proof_source,omitempty"`
	Detail         string `json:"detail,omitempty"`
	Time           string `json:"time"`
	SealedBase     string `json:"sealed_base,omitempty"`
	SealedCommit   string `json:"sealed_commit,omitempty"`
	PremergeParent string `json:"premerge_parent,omitempty"`
	ExpectedTree   string `json:"expected_tree,omitempty"`
	CarrierTree    string `json:"carrier_tree,omitempty"`
}

// Landings lists a task's landing attempts, oldest first.
func Landings(q coord.Querier, task int64) ([]Landing, error) {
	rows, err := q.Query(`SELECT effective_base, mode, outcome, pull_request, merge_commit, proof, proof_source, detail, time, sealed_base, sealed_commit, premerge_parent, expected_tree, carrier_tree FROM landings WHERE task = ? ORDER BY id`, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	landings := []Landing{}
	for rows.Next() {
		var l Landing
		if err := rows.Scan(&l.EffectiveBase, &l.Mode, &l.Outcome, &l.PullRequest, &l.MergeCommit, &l.Proof, &l.Source, &l.Detail, &l.Time, &l.SealedBase, &l.SealedCommit, &l.PremergeParent, &l.ExpectedTree, &l.CarrierTree); err != nil {
			return nil, err
		}
		landings = append(landings, l)
	}
	return landings, rows.Err()
}
