package artifact

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"time"

	"shephrd/internal/coord"
	"shephrd/internal/execution"
	"shephrd/internal/fault"
	"shephrd/internal/store"
)

func (s *Service) Release(ctx context.Context, id int64) (released, retained []string, err error) {
	return s.release(ctx, id, 0, false)
}

func (s *Service) RetryReleases(ctx context.Context) error {
	return s.reconcileReleases(ctx, true, 0, 0)
}

func (s *Service) RetryReleaseAfterExit(ctx context.Context, task, attempt int64) error {
	return s.reconcileReleases(ctx, true, task, attempt)
}

func (s *Service) ReconcileReleases(ctx context.Context) error {
	return s.reconcileReleases(ctx, false, 0, 0)
}

func (s *Service) reconcileReleases(ctx context.Context, background bool, task, attempt int64) error {
	rows, err := s.DB.QueryContext(ctx, `WITH last_retention AS (
		SELECT task, attempt, MAX(seq) AS seq FROM events WHERE ? AND name = 'workspace.retained'
		AND (? = 0 OR (task = ? AND attempt = ?)) GROUP BY task, attempt
	)
	SELECT a.task, a.n FROM attempts a JOIN tasks t ON t.id = a.task
	LEFT JOIN last_retention r ON r.task = a.task AND r.attempt = a.n
	LEFT JOIN events e ON e.seq = r.seq
	WHERE t.state = 'closed' AND a.workspace_state NOT IN ('none', 'released')
	AND (? = 0 OR (a.task = ? AND a.n = ?))
	AND (e.seq IS NULL OR (json_extract(e.data, '$.kind') = 'run_live'
		AND NOT EXISTS (SELECT 1 FROM runs WHERE task = a.task AND attempt = a.n AND liveness != 'exited')))
	ORDER BY a.task, a.n LIMIT CASE WHEN ? THEN 2 ELSE -1 END`, background, task, task, attempt, task, task, attempt, background)
	if err != nil {
		return err
	}
	defer rows.Close()
	var candidates [][2]int64
	for rows.Next() {
		var key [2]int64
		if err := rows.Scan(&key[0], &key[1]); err != nil {
			return err
		}
		candidates = append(candidates, key)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, key := range candidates {
		if _, _, err := s.releaseOne(ctx, key[0], key[1], false, false); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) release(ctx context.Context, id, onlyAttempt int64, discard bool) (released, retained []string, err error) {
	attempts, err := coord.Attempts(s.DB, `task = ? AND (? = 0 OR n = ?) AND workspace_state NOT IN ('none', 'released')`, id, onlyAttempt, onlyAttempt)
	if err != nil {
		return nil, nil, err
	}
	released, retained = []string{}, []string{}
	for _, a := range attempts {
		path, removed, err := s.releaseOne(ctx, id, a.N, discard, discard && onlyAttempt != 0)
		if err != nil {
			return nil, nil, err
		}
		if removed {
			released = append(released, path)
		} else if path != "" {
			retained = append(retained, path)
		}
	}
	return released, retained, nil
}

func (s *Service) releaseOne(ctx context.Context, id, attempt int64, discard, discardOpen bool) (string, bool, error) {
	t, err := coord.Load(s.DB, id)
	if err != nil || t.State != "closed" && !discardOpen {
		return "", false, err
	}
	a, err := coord.LoadAttempt(s.DB, id, attempt)
	if err != nil || a.WorkspaceState == "released" || a.WorkspaceState == "none" {
		return "", false, err
	}
	if t.State != "closed" {
		a, err = s.reserveOpenDiscard(ctx, a)
		if err != nil {
			return "", false, err
		}
	}

	refusal := s.releaseAttempt(ctx, s.DB, t, a, discard, discardOpen)
	removed := false
	err = s.DB.Write(ctx, func(tx *store.Tx) error {
		current, err := coord.LoadAttempt(tx, id, attempt)
		if err != nil {
			return err
		}
		removed = current.WorkspaceState == "released"
		if removed || current.WorkspaceState != a.WorkspaceState || current.Workspace != a.Workspace {
			return nil
		}
		if refusal != nil {
			t, err := coord.Load(tx, id)
			if err != nil {
				return err
			}
			return recordRetention(tx, t, current, fault.As(refusal))
		}
		removed = true
		return coord.SetWorkspaceState(tx, "system", current, "released", "")
	})
	return a.Workspace, removed, err
}

func (s *Service) reserveOpenDiscard(ctx context.Context, a *coord.Attempt) (current *coord.Attempt, err error) {
	err = s.DB.Write(ctx, func(tx *store.Tx) error {
		var err error
		current, err = coord.LoadAttempt(tx, a.Task, a.N)
		if err != nil || current.WorkspaceState != "held" {
			return err
		}
		if ok, err := removable(tx, current); err != nil {
			return err
		} else if !ok {
			return fault.New("run_live", "attempt %d may still have a live run; confirm its exit before discarding", a.N)
		}
		return coord.SetWorkspaceState(tx, "system", current, "releasing", "")
	})
	return current, err
}

func removable(q coord.Querier, a *coord.Attempt) (bool, error) {
	var alive int
	err := q.QueryRow(`SELECT COUNT(*) FROM runs WHERE task = ? AND attempt = ? AND liveness != 'exited'`, a.Task, a.N).Scan(&alive)
	return alive == 0, err
}

func (s *Service) releaseAttempt(ctx context.Context, q coord.Querier, t *coord.Task, a *coord.Attempt, discard, discardOpen bool) error {
	if a.WorkspaceState != "held" && !(discard && a.WorkspaceState == "releasing") {
		return fault.New("workspace_uncertain", "workspace state is %s; resolve its identity before removal", a.WorkspaceState)
	}
	if t.State != "closed" && (!discardOpen || !discard || a.WorkspaceState != "releasing") {
		return fault.New("workspace_uncertain", "open task attempt is not reserved for explicit discard")
	}
	if ok, err := removable(q, a); err != nil {
		return err
	} else if !ok {
		return fault.New("run_live", "a run may still be alive; wait for its confirmed exit and reconcile")
	}
	req := execution.RemoveRequest{Path: a.Workspace, Branch: a.Branch, Base: a.Base, Force: discard}
	if t.RepoID != 0 {
		var repoHost string
		if err := q.QueryRow(`SELECT path, host FROM repos WHERE id = ?`, t.RepoID).Scan(&req.Repo, &repoHost); err != nil {
			return err
		}
		if req.Branch != fmt.Sprintf("shephrd/%s/%d", t.Ref, a.N) || a.Host != repoHost {
			return fault.New("workspace_mismatch", "attempt branch or host does not match its repository; inspect the recorded workspace")
		}
	} else if a.Branch != "" {
		return fault.New("workspace_mismatch", "scratch workspace has an unexpected Git branch; inspect the recorded workspace")
	}
	host, err := s.Host(a.Host)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if discard {
		return host.Call(ctx, "remove_workspace", req, nil)
	}
	if a.Branch != "" {
		req.AcceptedCommit, err = acceptedReleaseCommit(q, t, a)
		if err != nil {
			return err
		}
		req.Reports, err = s.releaseReports(q, a)
		if err != nil {
			return err
		}
	}
	return host.Call(ctx, "release_workspace", req, nil)
}

func acceptedReleaseCommit(q coord.Querier, t *coord.Task, a *coord.Attempt) (string, error) {
	if t.Milestone == "merged" && (t.Reason == "accepted" || t.Reason == "delivered") && t.ArtifactID != 0 {
		art, err := Load(q, t.ArtifactID)
		if err != nil {
			return "", err
		}
		if art.Kind == "code" && art.TaskID == t.ID && art.Attempt == a.N && art.Attempt == t.Attempt && art.Branch == a.Branch && art.Base == a.Base {
			var delivered bool
			err = q.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE task = ? AND name = 'task.delivered' AND json_extract(data, '$.artifact') = ?)`, t.ID, art.Ref).Scan(&delivered)
			if err != nil || delivered {
				return art.Commit, err
			}
		}
	}
	var sealed bool
	if err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM artifacts WHERE task = ? AND attempt = ? AND kind = 'code')`, a.Task, a.N).Scan(&sealed); err != nil {
		return "", err
	}
	if sealed {
		return "", fault.New("workspace_unproved", "this attempt has a code seal without matching acceptance proof; inspect and preserve its work")
	}
	return "", nil
}

func (s *Service) releaseReports(q coord.Querier, a *coord.Attempt) ([]execution.ReportSnapshot, error) {
	rows, err := q.Query(`SELECT id FROM artifacts WHERE task = ? AND attempt = ? AND kind = 'report'`, a.Task, a.N)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var reports []execution.ReportSnapshot
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		art, err := Load(q, id)
		if err != nil {
			return nil, err
		}
		for _, f := range art.Files {
			body, err := os.ReadFile(BlobPath(s.Cfg, f.Digest))
			if err == nil && fmt.Sprintf("%x", sha256.Sum256(body)) == f.Digest && int64(len(body)) == f.Size {
				reports = append(reports, execution.ReportSnapshot{Path: f.Path, Digest: f.Digest, Size: f.Size})
			}
		}
	}
	return reports, rows.Err()
}

func recordRetention(tx *store.Tx, t *coord.Task, a *coord.Attempt, reason *fault.Error) error {
	var lastKind, lastReason string
	err := tx.QueryRow(`SELECT COALESCE(json_extract(data, '$.kind'), ''), json_extract(data, '$.reason')
		FROM events WHERE task = ? AND attempt = ? AND name = 'workspace.retained' ORDER BY seq DESC LIMIT 1`, t.ID, a.N).Scan(&lastKind, &lastReason)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if reason.Kind == lastKind && reason.Message == lastReason {
		return nil
	}
	seq, err := tx.Emit("workspace.retained", "system", t.ID, a.N, 0, map[string]any{
		"attempt": a.N, "path": a.Workspace, "kind": reason.Kind, "reason": reason.Message,
	})
	if err != nil {
		return err
	}
	return coord.WakeOwner(tx, t, seq)
}
