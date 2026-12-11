package artifact

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"shephrd/internal/config"
	"shephrd/internal/coord"
	"shephrd/internal/execution"
	"shephrd/internal/fault"
	"shephrd/internal/store"
)

type registration struct {
	PullRequest
	Task       string `json:"task"`
	Attempt    int64  `json:"attempt"`
	Branch     string `json:"branch"`
	Head       string `json:"head"`
	Forge      string `json:"forge"`
	RepoID     string `json:"repo_id"`
	Origin     string `json:"remote_fingerprint"`
	ReviewID   string `json:"review_id,omitempty"`
	ReviewedAt string `json:"reviewed_at,omitempty"`
	MergedAt   string `json:"merged_at,omitempty"`
	PriorSeal  string `json:"prior_seal,omitempty"`
}

func registered(q coord.Querier, task, attempt int64) (int64, registration, error) {
	var seq int64
	var data string
	var r registration
	err := q.QueryRow(`SELECT seq, data FROM events WHERE task = ? AND (? = 0 OR attempt = ?) AND name = 'pull_request.registered' ORDER BY seq DESC LIMIT 1`, task, attempt, attempt).Scan(&seq, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, r, nil
	}
	if err != nil {
		return 0, r, err
	}
	return seq, r, json.Unmarshal([]byte(data), &r)
}

func requireUnregistered(q coord.Querier, task, attempt int64) error {
	seq, _, err := registered(q, task, attempt)
	if err == nil && seq != 0 {
		return fault.New("stale_result", "a PR was registered during verification; retry with the registered checkpoint")
	}
	return err
}

func registrationAccess(q coord.Querier, c coord.Caller, t *coord.Task, self bool) error {
	if self {
		if c.Kind != "run" || c.Task != t.ID || t.Role != "worker" || c.Attempt != t.Attempt {
			return fault.New("forbidden", "only the current worker can register its own pull request")
		}
	} else if (c.Kind != "driver" && c.Kind != "run") || !coord.Owns(c, t) {
		return fault.New("not_owner", "only the authenticated owner can register a named task's pull request")
	}
	if c.Kind == "run" {
		return coord.RequireCurrent(q, c)
	}
	return nil
}

func (s *Service) RegisterPR(ctx context.Context, c coord.Caller, t *coord.Task, id string, self bool) (any, error) {
	if err := registrationAccess(s.DB, c, t, self); err != nil {
		return nil, err
	}
	landing := s.Cfg.Repos[t.Repo].Landing
	if t.Deliverable != "code" || t.State == "closed" || t.Attempt == 0 || landing.Mode != "pull_request" {
		return nil, fault.New("invalid_state", "registration requires a current open code attempt in pull_request mode")
	}
	a, err := coord.LoadAttempt(s.DB, t.ID, t.Attempt)
	if err != nil {
		return nil, err
	}
	if a.Branch == "" || a.Base == "" || a.WorkspaceState != "held" {
		return nil, fault.New("not_proven", "the current attempt has no confirmed workspace and branch")
	}
	seq, prior, err := registered(s.DB, t.ID, a.N)
	if err != nil {
		return nil, err
	}
	repo, branch, host, err := s.repo(t)
	if err != nil {
		return nil, err
	}
	var origin execution.PushResponse
	if err := host.Call(ctx, "remote_url", execution.PushRequest{Repo: repo}, &origin); err != nil {
		return nil, err
	}
	if origin.Remote == "" {
		return nil, fault.New("not_proven", "the repository has no origin")
	}
	var dep *coord.Task
	if a.StackedOn != 0 {
		dep, err = coord.Load(s.DB, a.StackedOn)
		if err != nil {
			return nil, err
		}
	}
	target, err := s.stackedTarget(ctx, t, landing, branch)
	if err != nil {
		return nil, err
	}
	seen, err := s.forge(ctx, landing, t, ForgeRequest{Operation: "identify_pr", Repo: ForgeRepo{Remote: origin.Remote}, Branch: a.Branch, PullRequest: id, Historical: !self && seq == 0})
	if err != nil {
		return nil, err
	}
	r := registration{PullRequest: PullRequest{Ref: seen.PullRequest, URL: seen.URL, Target: seen.Target, State: seen.State}, Task: t.Ref, Attempt: a.N,
		Branch: a.Branch, Head: seen.Head, Forge: landing.Forge, RepoID: seen.RepoID, Origin: remoteFingerprint(origin.Remote)}
	if seen.Outcome != "ok" || r.Ref == "" || r.URL == "" || r.RepoID == "" || r.Head == "" || r.Target != target ||
		(id != r.Ref && !strings.EqualFold(id, r.URL)) {
		return nil, fault.New("not_proven", "pull request does not match the current attempt's expected repository, base and head")
	}
	if seq != 0 && (prior.Ref != r.Ref || prior.URL != r.URL || prior.RepoID != r.RepoID || prior.Origin != r.Origin || prior.Forge != r.Forge) {
		return nil, fault.New("not_proven", "the attempt is already associated with another pull request or origin")
	}
	switch seen.State {
	case "open":
		if prior.State == "merged" || host.Name() != a.Host {
			return nil, fault.New("not_proven", "cannot confirm the PR from this attempt's workspace host")
		}
		if err := host.Call(ctx, "check_pr_checkpoint", execution.CheckpointRequest{
			VerifyRequest: execution.VerifyRequest{Repo: repo, Path: a.Workspace, Branch: a.Branch, Base: a.Base},
			Remote:        origin.Remote, Head: r.Head, Previous: prior.Head,
		}, nil); err != nil {
			return nil, err
		}
	case "merged":
		if self || t.State != "done" || t.ArtifactID == 0 || target != branch {
			return nil, fault.New("not_proven", "only the owner can backfill a merged PR for a current done seal on the default branch")
		}
		if seq == 0 {
			mergedAt, err := time.Parse(time.RFC3339Nano, seen.MergedAt)
			reviewedAt, reviewErr := time.Parse(time.RFC3339Nano, seen.ReviewedAt)
			if err != nil || reviewErr != nil || !reviewedAt.Before(mergedAt) || seen.ReviewID == "" {
				return nil, fault.New("not_proven", "backfill requires a submitted historical review of the candidate head before the merge")
			}
			var artifactID int64
			err = s.DB.QueryRow(`SELECT id FROM artifacts WHERE task = ? AND attempt = ? AND kind = 'code' AND branch = ? AND base = ? AND commit_sha = ? AND sealed_at < ? ORDER BY id DESC LIMIT 1`,
				t.ID, a.N, a.Branch, a.Base, r.Head, store.Timestamp(mergedAt)).Scan(&artifactID)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fault.New("not_proven", "backfill requires an exact seal of the historical head in this attempt before the merge")
			}
			if err != nil {
				return nil, err
			}
			r.PriorSeal, r.ReviewID, r.ReviewedAt, r.MergedAt = coord.ArtifactRef(artifactID), seen.ReviewID, seen.ReviewedAt, seen.MergedAt
		} else {
			r = prior
		}
		art, err := Load(s.DB, t.ArtifactID)
		if err != nil {
			return nil, err
		}
		if _, err := proveRegistration(ctx, host, repo, branch, origin.Remote, art, r, seen); err != nil {
			return nil, err
		}
	default:
		return nil, fault.New("not_proven", "pull request is neither open nor confirmed merged")
	}
	err = s.DB.Write(ctx, func(tx *store.Tx) error {
		current, err := coord.Load(tx, t.ID)
		if err != nil {
			return err
		}
		currentAttempt, err := coord.LoadAttempt(tx, t.ID, a.N)
		if err != nil {
			return err
		}
		if current.Revision != t.Revision || *a != *currentAttempt {
			return fault.New("stale_result", "%s changed while checking pull request registration", t.Ref)
		}
		if err := registrationAccess(tx, c, current, self); err != nil {
			return err
		}
		if dep != nil {
			d, err := coord.Load(tx, dep.ID)
			if err != nil {
				return err
			}
			if d.Revision != dep.Revision {
				return fault.New("stale_result", "the stack target changed during registration")
			}
		}
		now, latest, err := registered(tx, t.ID, a.N)
		if err != nil || (now != 0 && latest == r) {
			return err
		}
		if now != seq {
			return fault.New("stale_result", "the registered checkpoint changed during preflight")
		}
		var bound bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE name = 'pull_request.registered' AND (task != ? OR attempt != ?)
			AND json_extract(data,'$.forge') = ? AND json_extract(data,'$.repo_id') = ? AND json_extract(data,'$.ref') = ?)
			OR EXISTS(SELECT 1 FROM landings WHERE task = ? AND mode = 'pull_request' AND outcome = 'published')
			OR EXISTS(SELECT 1 FROM events WHERE task = ? AND attempt = ? AND name = 'pull_request.publication_started')`,
			t.ID, a.N, r.Forge, r.RepoID, r.Ref, t.ID, t.ID, a.N).Scan(&bound); err != nil {
			return err
		}
		if bound {
			return fault.New("not_proven", "the PR already belongs to another attempt or Shephrd publication has started")
		}
		_, err = tx.Emit("pull_request.registered", c.String(), t.ID, a.N, c.Run, r)
		return err
	})
	return r, err
}

func proveRegistration(ctx context.Context, host execution.Host, repo, branch, remote string, art *Artifact, r registration, seen *ForgeResponse) (*execution.RegisteredProof, error) {
	if remote == "" || r.Origin != remoteFingerprint(remote) || art.Task != r.Task || art.Attempt != r.Attempt || art.Branch != r.Branch ||
		seen.Outcome != "ok" || seen.State != "merged" || seen.Target != branch || seen.PullRequest != r.Ref || seen.URL != r.URL || seen.RepoID != r.RepoID || seen.Head != r.Head {
		return nil, fault.New("not_proven", "the registered PR does not match a merged checkpoint of this attempt on the default branch")
	}
	var proof execution.RegisteredProof
	err := host.Call(ctx, "prove_registered_pr", execution.RegisteredProofRequest{
		DeltaRequest: execution.DeltaRequest{Repo: repo, Branch: branch, Base: art.Base, Commit: art.Commit, Carrier: seen.MergeCommit}, Remote: remote, Head: r.Head,
	}, &proof)
	return &proof, err
}

func (s *Service) verifyRegistered(ctx context.Context, c coord.Caller, t *coord.Task, art *Artifact, landing config.Landing, seq int64, r registration) (*Delivered, error) {
	if landing.Mode != "pull_request" || r.Forge != landing.Forge {
		return nil, fault.New("not_proven", "registered forge configuration has changed")
	}
	repo, branch, host, err := s.repo(t)
	if err != nil {
		return nil, err
	}
	var origin execution.PushResponse
	if err := host.Call(ctx, "remote_url", execution.PushRequest{Repo: repo}, &origin); err != nil {
		return nil, err
	}
	if origin.Remote == "" || r.Origin != remoteFingerprint(origin.Remote) {
		return nil, fault.New("not_proven", "registered origin has changed")
	}
	seen, err := s.forge(ctx, landing, t, ForgeRequest{Operation: "identify_pr", Repo: ForgeRepo{Remote: origin.Remote}, Branch: r.Branch, PullRequest: r.Ref, URL: r.URL})
	if err != nil {
		return nil, fault.New("not_proven", "%v", err)
	}
	proof, err := proveRegistration(ctx, host, repo, branch, origin.Remote, art, r, seen)
	if err != nil {
		return nil, err
	}
	const kind = "registered_merge"
	source := "forge:" + landing.Forge
	err = s.DB.Write(ctx, func(tx *store.Tx) error {
		current, err := coord.Load(tx, t.ID)
		if err != nil {
			return err
		}
		latest, _, err := registered(tx, t.ID, t.Attempt)
		if err != nil {
			return err
		}
		if latest != seq {
			return fault.New("stale_result", "the registered checkpoint changed while proving the merge")
		}
		if _, err := tx.Exec(`INSERT INTO landings (task, artifact, mode, outcome, pull_request, merge_commit, proof, proof_source, detail, time, sealed_base, sealed_commit, premerge_parent, expected_tree, carrier_tree, effective_base)
			VALUES (?, ?, ?, 'merged', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, t.ID, art.ID, landing.Mode, r.Ref, seen.MergeCommit, kind, source, r.URL,
			store.Timestamp(tx.Now), art.Base, art.Commit, proof.Premerge, proof.ExpectedTree, proof.CarrierTree, branch); err != nil {
			return err
		}
		if _, err := tx.Emit("pull_request.proven", c.String(), t.ID, art.Attempt, c.Run, struct {
			execution.RegisteredProof
			Checkpoint int64  `json:"checkpoint"`
			Head       string `json:"head"`
			Carrier    string `json:"carrier"`
			Artifact   string `json:"artifact"`
		}{*proof, seq, r.Head, seen.MergeCommit, art.Ref}); err != nil {
			return err
		}
		return s.close(tx, c, current, art, kind, source, !coord.Owns(c, t))
	})
	if err != nil {
		return nil, err
	}
	pr := &PullRequest{Ref: r.Ref, URL: r.URL, Target: branch, State: "merged"}
	return s.finish(ctx, c, t.ID, &Delivered{Artifact: art, PullRequest: pr})
}
