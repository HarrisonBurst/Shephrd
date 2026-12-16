package artifact

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"shephrd/internal/coord"
	"shephrd/internal/store"
)

func (s *Service) ReleaseArchived(ctx context.Context, preview coord.ArchiveTask, key string) string {
	var outcome string
	err := s.DB.Write(ctx, func(tx *store.Tx) error {
		t, err := coord.Load(tx, preview.ID)
		if err != nil {
			return err
		}
		if t.State != "closed" {
			outcome = "retained: task is " + t.State
			return nil
		}
		current, err := coord.ArchiveContext(tx, t.ID)
		if err != nil {
			return err
		}
		if t.Driver != "driver:main" || !reflect.DeepEqual(current, preview) {
			outcome = "retained: ownership or task changed"
			return nil
		}
		if len(current.Attempts) != 1 {
			outcome = "skipped: no unique attempt"
			return nil
		}
		a := current.Attempts[0]
		if a.WorkspaceState != "held" {
			outcome = "skipped: workspace is " + a.WorkspaceState
			return nil
		}
		name := t.Repo
		if name == "" {
			name = "general"
		}
		expected := filepath.Join(s.Cfg.DataDir, "workspaces", name, fmt.Sprintf("%s-%d", t.Ref, a.N))
		if a.Host != s.Cfg.Host || a.N != t.Attempt || a.StackedOn != 0 || a.Workspace != expected || filepath.Base(name) != name || name == ".." || name == "." {
			outcome = "retained: uncertain local workspace identity"
			return nil
		}
		info, err := os.Lstat(expected)
		if err != nil || !info.IsDir() {
			outcome = "retained: cannot confirm workspace directory"
			return nil
		}
		statuses, err := coord.TaskStatuses(tx, t.ID)
		if err != nil {
			return err
		}
		if statuses[t.ID].ExecutionState != "idle" {
			outcome = "retained: execution not confirmed idle"
			return nil
		}
		var reason string
		err = tx.QueryRow(`SELECT CASE
 WHEN EXISTS(SELECT 1 FROM main_coordinator) OR NOT EXISTS(SELECT 1 FROM inbox_items WHERE task=?1 AND archive_key=?2) THEN 'ownership or archive changed'
 WHEN EXISTS(SELECT 1 FROM tasks WHERE id=?1 AND wake_at IS NOT NULL) THEN 'pending wake'
 WHEN EXISTS(SELECT 1 FROM main_review)
   OR EXISTS(SELECT 1 FROM pin_reviews WHERE task=?1 AND choice='')
   OR EXISTS(SELECT 1 FROM question_reviews q JOIN events e ON e.seq=q.event WHERE e.task=?1 AND q.choice='') THEN 'active review'
 WHEN NOT EXISTS(SELECT 1 FROM runs WHERE task=?1)
   OR EXISTS(SELECT 1 FROM runs WHERE task=?1 AND (
      host != ?4 OR liveness!='exited' OR COALESCE(exited_at,'')='' OR exit_status IS NULL
      OR launch_state IS NOT 'ready' OR COALESCE(launch_state_at,'')='' OR stop_reason='launch_revoked'
      OR COALESCE(pid,0)<=0 OR COALESCE(start_time,'')='')) THEN 'missing or conflicting run receipt'
 WHEN (SELECT count(*) FROM requests WHERE task=?1)!=1 OR EXISTS(SELECT 1 FROM requests WHERE task=?1 AND state!='answered') THEN 'shared or unresolved requests'
 WHEN EXISTS(SELECT 1 FROM tasks WHERE parent=?1) OR EXISTS(SELECT 1 FROM dependencies WHERE dependency=?1 OR task=?1) OR EXISTS(SELECT 1 FROM attempts WHERE stacked_on=?1) THEN 'children or dependencies'
 WHEN EXISTS(SELECT 1 FROM attempts WHERE task!=?1 AND workspace!='' AND (instr(lower(workspace)||'/',lower(?3)||'/')=1 OR instr(lower(?3)||'/',lower(workspace)||'/')=1)) THEN 'shared workspace'
 WHEN EXISTS(SELECT 1 FROM inbox_items i JOIN events e ON e.seq=i.event WHERE i.task=?1 AND (i.state!='acked' OR i.delivery='retrying' OR i.next_delivery IS NOT NULL OR (e.name='task.question' AND i.archive_key!=?2))) THEN 'other questions or pending delivery'
 WHEN EXISTS(SELECT 1 FROM artifacts WHERE task=?1 AND kind='report') THEN 'report workspace'
 ELSE '' END`, t.ID, key, a.Workspace, a.Host).Scan(&reason)
		if err != nil {
			return err
		}
		if reason != "" {
			outcome = "retained: " + reason
			return nil
		}
		if t.RepoID != 0 {
			commit, err := acceptedReleaseCommit(tx, t, a)
			if err != nil || commit == "" {
				outcome = "retained: missing exact merge proof"
				return nil
			}
		}
		if err := s.releaseAttempt(ctx, tx, t, a, false, false); err != nil {
			outcome = "inspect: " + err.Error()
			return nil
		}
		outcome = "released"
		return coord.SetWorkspaceState(tx, "system", a, "released", "")
	})
	if err != nil {
		return "uncertain, inspect before retry: " + err.Error()
	}
	return outcome
}
