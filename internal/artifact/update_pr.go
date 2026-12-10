package artifact

import (
	"context"
	"database/sql"
	"errors"

	"shephrd/internal/coord"
	"shephrd/internal/execution"
	"shephrd/internal/fault"
	"shephrd/internal/store"
)

type reviewPublication struct {
	Seq, Landing int64
	Head         string
	PR           PullRequest
}

func ownedReview(q coord.Querier, t *coord.Task, art *Artifact, forge, mode, fingerprint string) (reviewPublication, error) {
	var p reviewPublication
	err := q.QueryRow(`SELECT e.seq, l.id, a.commit_sha, l.pull_request, l.detail, l.effective_base
		FROM landings l JOIN artifacts a ON a.id = l.artifact JOIN events e ON e.task = l.task
		WHERE l.id = (SELECT MAX(id) FROM landings WHERE task = ? AND mode = 'pull_request' AND outcome = 'published')
		AND a.task = l.task AND a.attempt = ? AND a.kind = 'code' AND a.branch = ? AND l.effective_base != ''
		AND l.pull_request != '' AND l.detail != '' AND e.name IN ('task.published', 'pull_request.updated')
		AND json_extract(e.data, '$.artifact') = 'a_' || a.id AND json_extract(e.data, '$.branch') = a.branch
		AND json_extract(e.data, '$.pull_request') = l.pull_request AND json_extract(e.data, '$.url') = l.detail
		AND json_extract(e.data, '$.target') = l.effective_base AND json_extract(e.data, '$.forge') = ?
		AND json_extract(e.data, '$.merge_mode') = ? AND json_extract(e.data, '$.remote_fingerprint') = ?
		ORDER BY e.seq DESC LIMIT 1`, t.ID, art.Attempt, art.Branch, forge, mode, fingerprint).
		Scan(&p.Seq, &p.Landing, &p.Head, &p.PR.Ref, &p.PR.URL, &p.PR.Target)
	if errors.Is(err, sql.ErrNoRows) {
		return p, fault.New("landing_failed", "%s has no matching Shephrd-created review PR for this attempt, forge, origin and merge mode", t.Ref)
	}
	p.PR.State = "open"
	return p, err
}

func reviewIntent(q coord.Querier, t *coord.Task, after int64) (int64, error) {
	var seq int64
	err := q.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events WHERE task = ? AND name = 'pull_request.update_started' AND seq > ?`, t.ID, after).Scan(&seq)
	return seq, err
}

func reviewOwner(q coord.Querier, c coord.Caller, t *coord.Task) error {
	if !coord.Owns(c, t) {
		return fault.New("not_owner", "%s is owned by %s, not %s", t.Ref, t.Owner(), c)
	}
	if c.Kind == "run" {
		caller, err := coord.Load(q, c.Task)
		if err != nil {
			return err
		}
		if caller.Role != "driver" {
			return fault.New("not_owner", "workers cannot update pull requests")
		}
		return coord.RequireCurrent(q, c)
	}
	return nil
}

func (s *Service) UpdatePullRequest(ctx context.Context, c coord.Caller, t *coord.Task) (*Delivered, error) {
	if err := reviewOwner(s.DB, c, t); err != nil {
		return nil, err
	}
	if t.State != "done" || t.Deliverable != "code" || t.ArtifactID == 0 || t.Milestone == "merged" {
		return nil, fault.New("invalid_state", "%s has no current done code result awaiting review", t.Ref)
	}
	if _, err := Authorized(s.DB, s.Cfg, c, "land", t); err != nil {
		return nil, err
	}
	landing := s.Cfg.Repos[t.Repo].Landing
	if landing.Mode != "pull_request" {
		return nil, fault.New("landing_failed", "%s is not in pull_request landing mode", t.Ref)
	}
	art, err := Load(s.DB, t.ArtifactID)
	if err != nil {
		return nil, err
	}
	attempt, err := coord.LoadAttempt(s.DB, t.ID, t.Attempt)
	if err != nil {
		return nil, err
	}
	if art.Kind != "code" || art.TaskID != t.ID || art.Attempt != attempt.N || art.Branch == "" || art.Branch != attempt.Branch || art.Base != attempt.Base {
		return nil, fault.New("landing_failed", "the review seal does not match the current attempt")
	}
	repo, base, host, err := s.repo(t)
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
	fingerprint := remoteFingerprint(remote.Remote)
	owned, err := ownedReview(s.DB, t, art, landing.Forge, landing.Merge, fingerprint)
	if err != nil {
		return nil, err
	}
	pr := owned.PR
	interrupted := fault.New("landing_failed", "a prior update of %s was not confirmed; inspect %s and the branch manually before taking further action", t.Ref, pr.URL)
	if seq, err := reviewIntent(s.DB, t, owned.Seq); err != nil {
		return nil, err
	} else if seq != 0 {
		return nil, interrupted
	}
	if owned.Head == art.Commit {
		return nil, fault.New("landing_failed", "%s has no new sealed commit to publish", t.Ref)
	}
	checkTarget := func() error {
		target, err := s.stackedTarget(ctx, t, landing, base)
		if err != nil {
			return err
		}
		if target != pr.Target {
			return fault.New("landing_failed", "recorded PR %s is not on the expected base %s", pr.URL, target)
		}
		return nil
	}
	if err := checkTarget(); err != nil {
		return nil, err
	}
	git := execution.UpdateBranchRequest{Repo: repo, Remote: remote.Remote, Branch: art.Branch, Target: pr.Target, Old: owned.Head, Commit: art.Commit}
	gitState := func(op, expected string) error {
		var state execution.StateResponse
		if err := host.Call(ctx, op, git, &state); err != nil {
			return err
		}
		if state.State != expected {
			return fault.New("landing_failed", "repository host did not confirm %s for the review branch", expected)
		}
		return nil
	}
	if err := gitState("check_update_branch", "ready"); err != nil {
		return nil, err
	}
	inspect := func(head string) (*ForgeResponse, error) {
		return s.forge(ctx, landing, t, ForgeRequest{Operation: "inspect_pr", Repo: ForgeRepo{Remote: remote.Remote}, Branch: art.Branch,
			Commit: head, PullRequest: pr.Ref, URL: pr.URL, Target: pr.Target})
	}
	matches := func(o *ForgeResponse) bool {
		return o != nil && o.Outcome == "ok" && o.PullRequest == pr.Ref && o.URL == pr.URL && o.Target == pr.Target
	}
	observed, err := inspect(owned.Head)
	if err != nil {
		return nil, err
	}
	if !matches(observed) || observed.State != "open" || observed.Head != owned.Head {
		return nil, fault.New("landing_failed", "PR %s is not confirmed open on the recorded head and expected base; inspect it on the forge", pr.URL)
	}

	checkCurrent := func(tx *store.Tx) (*coord.Task, error) {
		current, err := coord.Load(tx, t.ID)
		if err != nil {
			return nil, err
		}
		if current.Revision != t.Revision || current.State != "done" || current.Attempt != art.Attempt || current.ArtifactID != art.ID || current.RepoID != t.RepoID {
			return nil, fault.New("landing_failed", "%s changed while updating the PR; inspect its current result", t.Ref)
		}
		var path, branch, name string
		if err := tx.QueryRow(`SELECT path, default_branch, host FROM repos WHERE id = ?`, current.RepoID).Scan(&path, &branch, &name); err != nil {
			return nil, err
		}
		if path != repo || branch != base || name != host.Name() {
			return nil, fault.New("landing_failed", "repository identity changed while updating %s", pr.URL)
		}
		p, err := ownedReview(tx, current, art, landing.Forge, landing.Merge, fingerprint)
		if err != nil {
			return nil, err
		}
		if p != owned {
			return nil, fault.New("landing_failed", "publication changed while updating %s", pr.URL)
		}
		return current, nil
	}
	var intent int64
	err = s.DB.Write(ctx, func(tx *store.Tx) error {
		current, err := checkCurrent(tx)
		if err != nil {
			return err
		}
		if err := reviewOwner(tx, c, current); err != nil {
			return err
		}
		if seq, err := reviewIntent(tx, current, owned.Seq); err != nil {
			return err
		} else if seq != 0 {
			return interrupted
		}
		grant, err := Authorized(tx, s.Cfg, c, "land", current)
		if err != nil {
			return err
		}
		if err := RecordUse(tx, grant, "land", current, c); err != nil {
			return err
		}
		intent, err = tx.Emit("pull_request.update_started", c.String(), current.ID, art.Attempt, 0, map[string]any{
			"prior_publication": owned.Seq, "artifact": art.Ref, "branch": art.Branch, "target": pr.Target,
			"pull_request": pr.Ref, "url": pr.URL, "old_head": owned.Head, "head": art.Commit,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := gitState("update_branch", "advanced"); err != nil {
		return nil, fault.New("landing_failed", "the push to %s did not confirm that Shephrd advanced the branch: %v; inspect the PR and branch manually", pr.URL, err)
	}
	unconfirmed := func(reason string) error {
		return fault.New("landing_failed", "branch %s advanced to %s, but this seal is not confirmed included in PR %s: %s; inspect the PR and branch manually and use proof to establish what landed",
			art.Branch, art.Commit, pr.URL, reason)
	}
	observed, err = inspect(art.Commit)
	if err != nil {
		return nil, unconfirmed(err.Error())
	}
	if !matches(observed) {
		return nil, unconfirmed("the recorded PR or base no longer matches")
	}
	if observed.State != "open" || observed.Head != art.Commit {
		if observed.State == "merged" && observed.Head == owned.Head && observed.MergeCommit != "" {
			var proof execution.StateResponse
			if err := host.Call(ctx, "check_old_review_merge", execution.ReviewMergeRequest{Repo: repo, Target: pr.Target, Base: art.Base,
				Old: owned.Head, Commit: art.Commit, Carrier: observed.MergeCommit}, &proof); err == nil && proof.State == "old_head_only" {
				return nil, unconfirmed("the PR merged the old head; this update is not in the merge")
			}
		}
		return nil, unconfirmed("the PR is not confirmed open at the new head")
	}
	if err := gitState("confirm_updated_branch", "confirmed"); err != nil {
		return nil, unconfirmed(err.Error())
	}
	if err := checkTarget(); err != nil {
		return nil, unconfirmed(err.Error())
	}
	var published *coord.Task
	err = s.DB.Write(ctx, func(tx *store.Tx) error {
		current, err := checkCurrent(tx)
		if err != nil {
			return err
		}
		if seq, err := reviewIntent(tx, current, owned.Seq); err != nil {
			return err
		} else if seq != intent {
			return interrupted
		}
		if _, err := tx.Exec(`INSERT INTO landings (task, artifact, mode, outcome, pull_request, detail, time, effective_base, sealed_commit)
			VALUES (?, ?, 'pull_request', 'published', ?, ?, ?, ?, ?)`, current.ID, art.ID, pr.Ref, pr.URL, store.Timestamp(tx.Now), pr.Target, art.Commit); err != nil {
			return err
		}
		if _, err := tx.Emit("pull_request.updated", c.String(), current.ID, art.Attempt, 0, map[string]any{
			"intent": intent, "task": current.Ref, "artifact": art.Ref, "branch": art.Branch, "head": art.Commit, "pull_request": pr.Ref, "url": pr.URL,
			"target": pr.Target, "merge_mode": landing.Merge, "forge": landing.Forge, "remote_fingerprint": fingerprint,
		}); err != nil {
			return err
		}
		if _, err := tx.Emit("land.attempted", c.String(), current.ID, art.Attempt, 0, map[string]any{
			"task": current.Ref, "commit": art.Commit, "mode": landing.Mode, "outcome": "published", "pull_request": pr.Ref,
		}); err != nil {
			return err
		}
		published = current
		current.Milestone = ""
		return coord.SetMilestone(tx, current, "published", false)
	})
	if err != nil {
		return nil, unconfirmed(err.Error())
	}
	return &Delivered{Task: published, Artifact: art, PullRequest: &pr, Released: []string{}, Retained: []string{}}, nil
}
