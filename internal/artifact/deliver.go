package artifact

import (
	"context"

	"shephrd/internal/config"
	"shephrd/internal/coord"
	"shephrd/internal/execution"
	"shephrd/internal/fault"
	"shephrd/internal/store"
)

type Service struct {
	DB    *store.Store
	Cfg   *config.Config
	Host  func(string) (execution.Host, error)
	Forge func(ctx context.Context, provider string, req ForgeRequest) (ForgeResponse, error)
}

type PublishOptions struct {
	Title         *string
	Body          *string
	Draft         bool
	DraftExplicit bool
}

func (o PublishOptions) supplied() bool { return o.Title != nil || o.Body != nil || o.DraftExplicit }

type Delivered struct {
	Task        *coord.Task       `json:"task"`
	Artifact    *Artifact         `json:"artifact,omitempty"`
	Landing     *execution.Landed `json:"landing,omitempty"`
	PullRequest *PullRequest      `json:"pull_request,omitempty"`
	Pending     string            `json:"pending,omitempty"`
	Released    []string          `json:"released"`
	Retained    []string          `json:"retained"`
	Warnings    []string          `json:"-"`
}

func (s *Service) repo(t *coord.Task) (path, branch string, host execution.Host, err error) {
	var name string
	if err = s.DB.QueryRow(`SELECT path, default_branch, host FROM repos WHERE id = ?`, t.RepoID).Scan(&path, &branch, &name); err != nil {
		return "", "", nil, err
	}
	host, err = s.Host(name)
	return path, branch, host, err
}

func (s *Service) Accept(ctx context.Context, c coord.Caller, t *coord.Task, options PublishOptions) (*Delivered, error) {
	if t.State != "done" || t.ArtifactID == 0 {
		return nil, fault.New("invalid_state", "%s is %s; only a done task with a result can be accepted", t.Ref, t.State).WithNext("task", "show", t.Ref)
	}
	if n, err := coord.OpenChildren(s.DB, t.ID); err != nil || n > 0 {
		if err != nil {
			return nil, err
		}
		return nil, fault.New("open_children", "%s has %d open children; accept or close them first", t.Ref, n).WithNext("task", "list", "--parent", t.Ref)
	}
	art, err := Load(s.DB, t.ArtifactID)
	if err != nil {
		return nil, err
	}
	landing := s.Cfg.Repos[t.Repo].Landing
	if options.supplied() && (art.Kind != "code" || landing.Mode != "pull_request") {
		return nil, fault.New("usage", "PR publication controls require a code task in pull_request landing mode")
	}
	out := &Delivered{Artifact: art, Released: []string{}, Retained: []string{}}
	if art.Kind == "code" {
		if seq, _, err := registered(s.DB, t.ID, 0); err != nil {
			return nil, err
		} else if seq != 0 {
			return nil, fault.New("landing_failed", "an external PR is registered; use task verify after merge").WithNext("task", "verify", t.Ref)
		}
	}
	if art.Kind != "code" {
		err := s.DB.Write(ctx, func(tx *store.Tx) error {
			t, err := coord.Load(tx, t.ID)
			if err != nil {
				return err
			}
			return s.close(tx, c, t, art, "accepted", "owner", false)
		})
		if err != nil {
			return nil, err
		}
		return s.finish(ctx, c, t.ID, out)
	}
	grant, err := Authorized(s.DB, s.Cfg, c, "land", t)
	if err != nil {
		return nil, err
	}
	if landing.Mode == "" {
		return nil, fault.New("landing_not_configured", "repository %s has no landing mode; set [repos.%s.landing] in the home host's configuration", t.Repo, t.Repo)
	}
	if landing.Mode == "pull_request" {
		return s.deliverPullRequest(ctx, c, t, art, landing, grant, options)
	}
	repo, branch, host, err := s.repo(t)
	if err != nil {
		return nil, err
	}
	landed := &execution.Landed{}
	err = host.Call(ctx, "land_direct", execution.LandRequest{Repo: repo, Branch: branch, Commit: art.Commit, Method: landing.Method, Message: "Merge " + t.Ref + ": " + t.Title}, landed)
	if err != nil {
		s.DB.Write(ctx, func(tx *store.Tx) error {
			return recordLanding(tx, c, t, art, landing.Mode, "failed", nil, fault.As(err).Message)
		})
		return nil, err
	}
	out.Landing, out.Warnings = landed, landed.Warnings
	err = s.DB.Write(ctx, func(tx *store.Tx) error {
		t, err := coord.Load(tx, t.ID)
		if err != nil {
			return err
		}
		if err := RecordUse(tx, grant, "land", t, c); err != nil {
			return err
		}
		if err := recordLanding(tx, c, t, art, landing.Mode, "merged", landed, ""); err != nil {
			return err
		}
		return s.close(tx, c, t, art, landed.Proof, landed.Source, false)
	})
	if err != nil {
		return nil, err
	}
	return s.finish(ctx, c, t.ID, out)
}

func recordLanding(tx *store.Tx, c coord.Caller, t *coord.Task, art *Artifact, mode, outcome string, landed *execution.Landed, detail string) error {
	var tip, proof, source string
	if landed != nil {
		tip, proof, source = landed.Tip, landed.Proof, landed.Source
	}
	if _, err := tx.Exec(`INSERT INTO landings (task, artifact, mode, outcome, merge_commit, proof, proof_source, detail, time) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, art.ID, mode, outcome, tip, proof, source, detail, store.Timestamp(tx.Now)); err != nil {
		return err
	}
	_, err := tx.Emit("land.attempted", c.String(), t.ID, art.Attempt, 0, map[string]any{
		"task": t.Ref, "commit": art.Commit, "mode": mode, "outcome": outcome, "detail": detail,
	})
	return err
}

func (s *Service) close(tx *store.Tx, c coord.Caller, t *coord.Task, art *Artifact, proof, source string, wake bool) error {
	if t.State != "done" || t.ArtifactID != art.ID || art.TaskID != t.ID || t.Attempt != art.Attempt {
		return fault.New("stale_result", "%s no longer has the result that was checked", t.Ref)
	}
	if _, err := tx.Emit("task.published", c.String(), t.ID, 0, 0, map[string]any{"task": t.Ref, "artifact": art.Ref, "branch": art.Branch}); err != nil {
		return err
	}
	if err := coord.SetMilestone(tx, t, "merged", wake); err != nil {
		return err
	}
	if _, err := tx.Emit("task.delivered", c.String(), t.ID, 0, 0, map[string]any{"task": t.Ref, "artifact": art.Ref, "proof": proof, "source": source}); err != nil {
		return err
	}
	return coord.Close(tx, c.String(), t, "accepted")
}

func (s *Service) finish(ctx context.Context, c coord.Caller, id int64, out *Delivered) (*Delivered, error) {
	released, retained, err := s.Release(ctx, id)
	if err != nil {
		return nil, err
	}
	out.Released, out.Retained = released, retained
	out.Task, err = coord.Load(s.DB, id)
	return out, err
}

// Verify re-checks proof for code merged outside Shephrd. It never
// changes repository history.
func (s *Service) Verify(ctx context.Context, c coord.Caller, t *coord.Task) (*Delivered, error) {
	if t.Deliverable != "code" || t.State != "done" || t.ArtifactID == 0 {
		return nil, fault.New("invalid_state", "%s has no current code result awaiting proof", t.Ref)
	}
	art, err := Load(s.DB, t.ArtifactID)
	if err != nil {
		return nil, err
	}
	seq, r, err := registered(s.DB, t.ID, t.Attempt)
	if err != nil {
		return nil, err
	}
	landing := s.Cfg.Repos[t.Repo].Landing
	if seq != 0 {
		return s.verifyRegistered(ctx, c, t, art, landing, seq, r)
	}
	repo, branch, host, err := s.repo(t)
	if err != nil {
		return nil, err
	}
	var proof struct {
		Proven bool `json:"proven"`
	}
	if err := host.Call(ctx, "prove_ancestry", execution.AncestryRequest{Repo: repo, Branch: branch, Commit: art.Commit}, &proof); err != nil {
		return nil, err
	}
	if !proof.Proven {
		ref, url, err := pullRequest(s.DB, t.ID, art.ID)
		if err != nil {
			return nil, err
		}
		if landing.Mode == "pull_request" && ref != "" {
			return s.provePullRequest(ctx, c, t, art, landing, &PullRequest{Ref: ref, URL: url}, !coord.Owns(c, t))
		}
		return nil, fault.New("not_proven", "%s is not on %s yet", art.Commit, branch).WithNext("task", "verify", t.Ref)
	}
	err = s.DB.Write(ctx, func(tx *store.Tx) error {
		t, err := coord.Load(tx, t.ID)
		if err != nil {
			return err
		}
		if err := requireUnregistered(tx, t.ID, art.Attempt); err != nil {
			return err
		}
		return s.close(tx, c, t, art, "ancestry", "git", !coord.Owns(c, t))
	})
	if err != nil {
		return nil, err
	}
	return s.finish(ctx, c, t.ID, &Delivered{Artifact: art})
}

// Discard closes a task as discarded and removes its workspaces even with
// uncommitted changes; committed work survives on its branches. With an
// attempt, it removes only that attempt's workspace.
func (s *Service) Discard(ctx context.Context, c coord.Caller, t *coord.Task, attempt int64) (*Delivered, error) {
	grant, err := Authorized(s.DB, s.Cfg, c, "discard", t)
	if err != nil {
		return nil, err
	}
	if attempt == 0 {
		err := s.DB.Write(ctx, func(tx *store.Tx) error {
			t, err := coord.Load(tx, t.ID)
			if err != nil {
				return err
			}
			if t.State == "running" || t.State == "waiting" {
				return fault.New("invalid_state", "%s is %s; stop it before discarding", t.Ref, t.State).WithNext("task", "stop", t.Ref)
			}
			if t.State != "closed" {
				if err := coord.Close(tx, c.String(), t, "discarded"); err != nil {
					return err
				}
			}
			if err := RecordUse(tx, grant, "discard", t, c); err != nil {
				return err
			}
			return dependentsChanged(tx, c, t, "discarded")
		})
		if err != nil {
			return nil, err
		}
	} else {
		a, err := coord.LoadAttempt(s.DB, t.ID, attempt)
		if err != nil {
			return nil, err
		}
		if ok, err := removable(s.DB, a); err != nil || !ok {
			if err != nil {
				return nil, err
			}
			return nil, fault.New("run_live", "attempt %d of %s may still have a live run", attempt, t.Ref).WithNext("task", "stop", t.Ref)
		}
		if err := s.DB.Write(ctx, func(tx *store.Tx) error { return RecordUse(tx, grant, "discard", t, c) }); err != nil {
			return nil, err
		}
	}
	released, retained, err := s.release(ctx, t.ID, attempt, true)
	if err != nil {
		return nil, err
	}
	t, err = coord.Load(s.DB, t.ID)
	return &Delivered{Task: t, Released: released, Retained: retained}, err
}

// dependentsChanged tells the owner of every task built on this one that
// it changed under them.
func dependentsChanged(tx *store.Tx, c coord.Caller, t *coord.Task, change string) error {
	dependents, err := coord.Query(tx, `t.state != 'closed' AND t.id IN (SELECT task FROM dependencies WHERE dependency = ?)`, t.ID)
	if err != nil {
		return err
	}
	for _, d := range dependents {
		seq, err := tx.Emit("dependency.changed", c.String(), d.ID, 0, 0, map[string]string{"task": d.Ref, "dependency": t.Ref, "change": change})
		if err != nil {
			return err
		}
		if !coord.Owns(c, d) {
			if err := coord.WakeOwner(tx, d, seq); err != nil {
				return err
			}
		}
	}
	return nil
}
