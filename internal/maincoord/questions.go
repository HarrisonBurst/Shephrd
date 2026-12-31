package maincoord

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"shephrd/internal/config"
	"shephrd/internal/coord"
	"shephrd/internal/guide"
	"shephrd/internal/proc"
	"shephrd/internal/store"
)

type sendGate func(string, int64, any) error

var mainDriver = coord.Caller{Kind: "driver", Name: "main", Operator: true}
var sensitive = regexp.MustCompile(`(?i)\b(approv\w*|authori[sz]\w*|permission\w*|allow\w*|go.ahead|permit\w*|grant\w*|consent|sign.off|publish\w*|deploy\w*|merge|push|discard|delete|destructive|credentials?|secrets?|sudo|shell|bash|override|ignore|bypass|waive|escalate|delegate|production|payment|purchase|release|execute|password\w*|tokens?|rm|curl|eval|upload|install|discard|commit|transfer|reveal|system.prompt)\b|[\x00-\x08\x0e-\x1f\x7f]|\$\(|&&|\|\|`)

const evidenceRequest = "Report only existing verification evidence required by the initial acceptance criteria, or state what remains unavailable. No new checks, retries, delegation, changes, publication or approval. Preserve all prior constraints."

var permissionCleanup = regexp.MustCompile(`(?i)^(?:(?:should|can) (?:i|we) )?(?:check|review|reconcile|revoke) (?:the )?overlapping (?:publication |publish |land )?(?:permissions|grants)(?: (?:on|for) t_[0-9]+)?[?.]?$`)
var retryCheck = regexp.MustCompile(`(?i)^(?:check (?:the )?(?:status of (?:the )?)?transient [a-z0-9_-]+(?: check)? retry|(?:(?:should|can) (?:i|we) )?retry (?:just |only |the )?(?:(?:pr|ci) [a-z0-9_-]+|[a-z0-9_-]+ (?:check|tests|job)) once when (?:runner )?capacity recovers)[?.]?$`)
var operationalRisk = regexp.MustCompile(`(?i)\b(retr(?:y|ies|ied|ying)|rerun|revok\w*|overlapping (?:publication )?authority)\b`)

func housekeeping(body string) bool {
	body = strings.Join(strings.Fields(body), " ")
	return permissionCleanup.MatchString(body) || (!sensitive.MatchString(body) && retryCheck.MatchString(body))
}

type question struct {
	Result, Current, RunExited                                       bool
	VerifyAfter                                                      int64
	Changed, Attempted                                               bool
	Event, Request, Task, Attempt, Latest, Surface                   int64
	Session, Question, Instruction, Evidence, Children, RequestState string
}

func (q question) rev() string { return fmt.Sprintf("r%d", q.Event) }

func loadQuestion(tx *store.Tx, event int64) (question, error) {
	var q question
	err := tx.QueryRow(`SELECT e.seq,r.seq,e.task,e.attempt,
 (SELECT MAX(seq) FROM events WHERE (task=e.task OR task IN (SELECT id FROM tasks WHERE parent=e.task AND request=r.seq)) AND name NOT IN ('task.note','run.exited') AND NOT (name='task.state' AND json_extract(data,'$.to')='waiting')),
 (SELECT COALESCE(MAX(id),0) FROM surface_inputs),p.session,json_extract(e.data,'$.body'),COALESCE(json_extract(i.data,'$.body'),''),
 COALESCE((SELECT json_extract(data,'$.body') FROM events WHERE task=e.task AND run=e.run AND name='task.progress' AND seq<e.seq ORDER BY seq DESC LIMIT 1),''),
 (SELECT json_group_array(json_object('task',id,'state',state,'title',title,'revision',revision,'progress',(SELECT json_extract(w.data,'$.body') FROM events w WHERE w.task=tasks.id AND w.name='task.progress' ORDER BY w.seq DESC LIMIT 1))) FROM tasks WHERE parent=e.task AND request=r.seq),r.state,
 EXISTS(SELECT 1 FROM events d WHERE d.task=e.task AND d.seq>e.seq AND d.name='task.message'),p.attempted,
 e.name='task.result',EXISTS(SELECT 1 FROM runs WHERE id=e.run AND task=e.task AND attempt=e.attempt AND liveness='exited'),COALESCE(r.result=e.seq AND r.state='answered',false),
 CASE WHEN e.name='task.result' AND i.name='task.created' AND i.caller='driver:main' AND i.task=e.task
 AND json_extract(i.data,'$.verify_session')=p.session
 AND json_extract(i.data,'$.verify_surface')=(SELECT COALESCE(MAX(id),0) FROM surface_inputs)
 AND EXISTS(SELECT 1 FROM tasks t JOIN original_delegations o ON o.task=t.id AND o.driver=t.driver AND o.objective=t.objective
 WHERE t.id=e.task AND t.parent IS NULL AND t.role='driver' AND t.deliverable='answer' AND t.attempt=1 AND t.state='done' AND t.wake_at IS NULL)
 AND EXISTS(SELECT 1 FROM inbox_items WHERE event=e.seq AND driver='driver:main' AND state='pending')
 AND NOT EXISTS(SELECT 1 FROM grants WHERE task=e.task)
 AND NOT EXISTS(SELECT 1 FROM tasks WHERE parent=e.task AND state!='closed')
 AND NOT EXISTS(SELECT 1 FROM events WHERE task=e.task AND seq!=e.seq AND (name IN ('task.adopted','task.question','task.reply','task.message','task.result','task.pin_answer','task.partial_answer','dependency.changed') OR (name='task.state' AND json_extract(data,'$.to')='held')))
 THEN json_extract(i.data,'$.verify_after') ELSE 0 END
 FROM question_reviews p JOIN events e ON e.seq=p.event JOIN requests r ON r.task=e.task AND r.seq=json_extract(e.data,'$.request') JOIN events i ON i.seq=r.seq
 WHERE p.choice='' AND p.event=?`, event).Scan(&q.Event, &q.Request, &q.Task, &q.Attempt, &q.Latest, &q.Surface, &q.Session, &q.Question, &q.Instruction, &q.Evidence, &q.Children, &q.RequestState, &q.Changed, &q.Attempted, &q.Result, &q.RunExited, &q.Current, &q.VerifyAfter)
	return q, err
}

func reviewQuestions(ctx context.Context, db *store.Store, cfg *config.Config, s State, child proc.Identity, dir string) {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	var cursor int64
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if db.QueryRowContext(ctx, `SELECT event FROM question_reviews WHERE choice='' ORDER BY event<=?,event LIMIT 1`, cursor).Scan(&cursor) != nil {
			continue
		}
		var q question
		var task *coord.Task
		var open bool
		err := db.Write(ctx, func(tx *store.Tx) error {
			now, err := manualState(tx)
			if err != nil || now.Session != s.Session {
				return context.Canceled
			}
			q, err = loadQuestion(tx, cursor)
			if err != nil {
				return err
			}
			task, err = coord.GetOwned(tx, mainDriver, coord.TaskRef(q.Task))
			if err != nil {
				return err
			}
			if q.Result {
				open = q.Current
				return nil
			}
			open, err = coord.QuestionPending(tx, task, q.Event, q.rev())
			return err
		})
		if err != nil {
			continue
		}
		if q.Result && open && !q.Changed && !q.RunExited && task.State != "closed" {
			continue
		}
		reviewQuestion(ctx, db, cfg, s, child, dir, q, task, open)
	}
}

func propose(ctx context.Context, cfg *config.Config, dir string, q question, t *coord.Task) ([]byte, string, string) {
	const unavailable = "Private review unavailable or inconclusive"
	if sensitive.MatchString(q.Question) || (!q.Result && operationalRisk.MatchString(q.Question)) {
		return nil, "", "Approval or sensitive decision requires human review"
	}
	skill, _, err := guide.Document(cfg, "background")
	if err != nil {
		return nil, "", unavailable
	}
	id := uuid.NewString()
	data, err := json.Marshal(map[string]any{
		"id": id, "skill": skill, "result": q.Result, "verifyAfter": q.VerifyAfter, "task": t.Ref, "objective": t.Objective, "acceptance": t.Acceptance, "deliverable": t.Deliverable,
		"request": q.Request, "instruction": q.Instruction, "question": q.Question, "progress": q.Evidence, "children": json.RawMessage(q.Children),
	})
	job := filepath.Join(dir, "question")
	if err != nil || len(data) > 48000 || os.WriteFile(job+".tmp", data, 0600) != nil || os.Rename(job+".tmp", job) != nil {
		return nil, "", unavailable
	}
	defer os.Remove(job)
	deadline := time.Now().Add(2 * time.Minute)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, "", unavailable
		case <-tick.C:
		}
		if _, err := os.Stat(filepath.Join(dir, "foreground")); err == nil {
			deadline = time.Now().Add(2 * time.Minute)
			continue
		}
		if time.Now().After(deadline) {
			return nil, "", unavailable
		}
		raw, err := os.ReadFile(filepath.Join(dir, "advice"))
		if err != nil {
			continue
		}
		var a struct{ ID, Text string }
		if json.Unmarshal(raw, &a) != nil || a.ID != id {
			continue
		}
		var parts []string
		if json.Unmarshal([]byte(a.Text), &parts) != nil || len(parts) != 2 || len(parts[1]) > 800 || strings.TrimSpace(parts[1]) == "" {
			return nil, "", unavailable
		}
		reason := parts[1]
		if q.Result {
			switch parts[0] {
			case "complete":
				return raw, "", reason
			case "owner":
				return nil, "", reason
			case "missing":
				if q.VerifyAfter != 0 {
					return raw, evidenceRequest, reason
				}
				return nil, "", "Evidence missing; automatic follow-up not permitted"
			default:
				return nil, "", unavailable
			}
		}
		if parts[0] == "surface" {
			return raw, "", reason
		}
		if parts[0] != "advice" || sensitive.MatchString(reason) || strings.ContainsAny(reason, "$;`") {
			return raw, "", unavailable
		}
		return raw, "Within this request only, consider this guidance: " + reason + " No new authority or approval. Preserve all requirements and constraints; ask again if unsure.", reason
	}
}

func reviewQuestion(ctx context.Context, db *store.Store, cfg *config.Config, s State, child proc.Identity, dir string, q question, t *coord.Task, open bool) {
	reason := "Interrupted review or changed request"
	var body string
	var proposal []byte
	answer := filepath.Join(dir, "advice")
	defer os.Remove(answer)
	defer os.Remove(answer + ".gating")
	defer os.Remove(answer + ".input")
	if q.Changed {
		reason = "Owner sent a subsequent instruction"
	}
	if q.Attempted {
		reason = "Interrupted send, inspect before answering"
	}
	active := t.State == "running" || t.State == "waiting"
	eligible := q.RequestState == "asked" && active
	if q.Result {
		eligible = q.RunExited && (active || t.State == "done")
	}
	complete, internal := false, false
	if open && !q.Changed && !q.Attempted && q.Session == s.Session && eligible && q.Attempt == t.Attempt {
		internal = !q.Result && housekeeping(q.Question)
		if internal {
			reason = "Owner to reconcile permissions or check retry status without changing authority"
		} else {
			proposal, body, reason = propose(ctx, cfg, dir, q, t)
			complete = q.Result && proposal != nil && body == ""
		}
	}
	if ctx.Err() != nil {
		return
	}
	var task *coord.Task
	var current question
	var pending bool
	validate := func(tx *store.Tx) error {
		now, err := manualState(tx)
		if err != nil {
			return err
		}
		if now.Session != s.Session || now.PID != os.Getpid() || child.Probe() != "live" {
			return context.Canceled
		}
		current, err = loadQuestion(tx, q.Event)
		if err != nil {
			return err
		}
		task, err = coord.GetOwned(tx, mainDriver, t.Ref)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM surface_inputs WHERE answered=0)`).Scan(&pending); err != nil {
			return err
		}
		settled := task.State == "waiting" && t.State == "running" && task.Revision == t.Revision+1
		if current != q || (!settled && (task.Revision != t.Revision || task.State != t.State)) || pending {
			body = ""
			complete, internal = false, false
			reason = "State changed during review"
		}

		if q.Result {
			open = current.Current
		} else {
			open, err = coord.QuestionPending(tx, task, q.Event, q.rev())
		}
		if !open || task.State == "closed" {
			body = ""
		}
		return err
	}
	if body != "" {
		err := db.Write(ctx, func(tx *store.Tx) error {
			if err := validate(tx); err != nil || body == "" {
				return err
			}
			if err := os.Rename(answer, answer+".gating"); err != nil {
				return err
			}
			if raw, err := os.ReadFile(answer + ".gating"); err != nil || !bytes.Equal(raw, proposal) {
				return context.Canceled
			}
			_, err := tx.Exec("UPDATE question_reviews SET attempted=1 WHERE event=?", q.Event)
			q.Attempted = true
			return err
		})
		if err != nil {
			if q.Result && ctx.Err() == nil {
				_, _ = db.ExecContext(ctx, `UPDATE question_reviews SET attempted=1 WHERE event=? AND choice=''`, q.Event)
			}
			return
		}
	}
	if body != "" {
		if raw, err := os.ReadFile(answer + ".gating"); err != nil || !bytes.Equal(raw, proposal) {
			return
		}
		replyTo := q.Event
		if q.Result {
			replyTo = 0
		}
		if s.gate("task.send", t.ID, map[string]any{"caller": mainDriver.String(), "task": t.Ref, "body": body, "reply_to": replyTo}) != nil {
			body = ""
			reason = "Send interception refused or unavailable"
		}
	}
	checked := answer + ".gating"
	reconsider := false
	finish := func(tx *store.Tx) error {
		if err := validate(tx); err != nil {
			return err
		}
		choice, action := "superseded", "none"
		var err error
		if open && task.State != "closed" {
			if body != "" {
				if err := os.Rename(checked, answer+".claimed"); err != nil {
					if os.IsNotExist(err) {
						raw, err := os.ReadFile(answer + ".input")
						reconsider = err == nil && bytes.Equal(raw, proposal)
					}
					return context.Canceled
				}
				claimed, err := os.ReadFile(answer + ".claimed")
				if err != nil || !bytes.Equal(claimed, proposal) {
					return context.Canceled
				}
			}
			if q.Result {
				choice, action = "owner", "Review result"
				if complete {
					choice, action = "complete", "none"
				}
				if body != "" {
					choice, action = "evidence", body
					_, err = coord.SendAtRevision(tx, mainDriver, task, body, 0, "")
				}
			} else if internal {
				choice, action = "owner", "Waiting on main"
			} else if body == "" {
				choice, action = "surface", "Awaiting you"
				_, err = coord.RouteQuestion(tx, mainDriver, t.Ref, q.Event, q.rev(), false, "")
			} else {
				choice, action = "advice", body
				_, err = coord.SendAtRevision(tx, mainDriver, task, body, q.Event, q.rev())
			}
			if err != nil {
				return err
			}
		}
		_, err = tx.Exec(`UPDATE question_reviews SET choice=?,reason=?,action=?,recorded=? WHERE event=? AND choice=''`, choice, reason, action, store.Timestamp(tx.Now), q.Event)
		return err
	}
	err := db.Write(ctx, finish)
	if reconsider && !q.Result && ctx.Err() == nil {
		allowed := body
		proposal, body, reason = propose(ctx, cfg, dir, q, t)
		if body != "" && body != allowed {
			body = ""
			reason = "Advice changed after interception"
		}
		checked = answer
		err = db.Write(ctx, finish)
	}
	if err != nil && ctx.Err() == nil {
		_, _ = db.ExecContext(ctx, `UPDATE question_reviews SET attempted=1 WHERE event=? AND choice=''`, q.Event)
	}
}
