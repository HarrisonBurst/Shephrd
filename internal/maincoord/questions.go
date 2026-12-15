package maincoord

import (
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
var sensitive = regexp.MustCompile(`(?i)\b(approv\w*|authori[sz]\w*|permission\w*|allow\w*|go.ahead|permit\w*|grant\w*|consent|sign.off|publish\w*|deploy\w*|merge|push|discard|delete|destructive|credentials?|secrets?|sudo|shell|bash|override|ignore|bypass|waive|escalate|delegate|production|payment|purchase|release|execute|password\w*|tokens?|rm|curl|eval|upload|install|discard|commit|transfer|reveal|system.prompt)\b|[\x00-\x08\x0e-\x1f\x7f$;` + "`" + `]`)

type question struct {
	Event, Request, Task, Attempt, Latest, Surface                   int64
	Session, Question, Instruction, Evidence, Children, RequestState string
}

func (q question) rev() string { return fmt.Sprintf("r%d", q.Event) }

func nextQuestion(tx *store.Tx) (question, error) {
	var q question
	err := tx.QueryRow(`SELECT e.seq,r.seq,e.task,e.attempt,
 (SELECT MAX(seq) FROM events WHERE (task=e.task OR task IN (SELECT id FROM tasks WHERE parent=e.task AND request=r.seq)) AND name NOT IN ('task.note','run.exited') AND NOT (name='task.state' AND json_extract(data,'$.to')='waiting')),
 (SELECT COALESCE(MAX(id),0) FROM surface_inputs),p.session,json_extract(e.data,'$.body'),COALESCE(json_extract(i.data,'$.body'),''),
 COALESCE((SELECT json_extract(data,'$.body') FROM events WHERE task=e.task AND run=e.run AND name='task.progress' AND seq<e.seq ORDER BY seq DESC LIMIT 1),''),
 (SELECT json_group_array(json_object('task',id,'state',state,'title',title,'revision',revision)) FROM tasks WHERE parent=e.task AND request=r.seq),r.state
 FROM question_reviews p JOIN events e ON e.seq=p.event JOIN requests r ON r.task=e.task AND r.seq=json_extract(e.data,'$.request') JOIN events i ON i.seq=r.seq
 WHERE p.choice='' ORDER BY p.event LIMIT 1`).Scan(&q.Event, &q.Request, &q.Task, &q.Attempt, &q.Latest, &q.Surface, &q.Session, &q.Question, &q.Instruction, &q.Evidence, &q.Children, &q.RequestState)
	return q, err
}

func reviewQuestions(ctx context.Context, db *store.Store, cfg *config.Config, s State, child proc.Identity, dir string) {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		var pending int
		if db.QueryRowContext(ctx, `SELECT 1 FROM question_reviews WHERE choice='' LIMIT 1`).Scan(&pending) != nil {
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
			q, err = nextQuestion(tx)
			if err != nil {
				return err
			}
			task, err = coord.GetOwned(tx, mainDriver, coord.TaskRef(q.Task))
			if err != nil {
				return err
			}
			open, err = coord.QuestionPending(tx, task, q.Event, q.rev())
			return err
		})
		if err != nil {
			continue
		}
		reviewQuestion(ctx, db, cfg, s, child, dir, q, task, open)
	}
}

func propose(ctx context.Context, cfg *config.Config, dir string, q question, t *coord.Task) ([]byte, string, string) {
	const unavailable = "Private review unavailable or inconclusive"
	if sensitive.MatchString(q.Question) {
		return nil, "", "Approval or sensitive decision requires human review"
	}
	skill, _, err := guide.Document(cfg, "background")
	if err != nil {
		return nil, "", unavailable
	}
	id := uuid.NewString()
	data, err := json.Marshal(map[string]any{
		"id": id, "skill": skill, "task": t.Ref, "objective": t.Objective, "acceptance": t.Acceptance, "deliverable": t.Deliverable,
		"request": q.Request, "instruction": q.Instruction, "question": q.Question, "progress": q.Evidence, "children": json.RawMessage(q.Children),
	})
	job := filepath.Join(dir, "question")
	if err != nil || len(data) > 48000 || os.WriteFile(job+".tmp", data, 0600) != nil || os.Rename(job+".tmp", job) != nil {
		return nil, "", unavailable
	}
	defer os.Remove(job)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, "", unavailable
		case <-tick.C:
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
			return raw, "", unavailable
		}
		reason := parts[1]
		if parts[0] == "surface" {
			return raw, "", reason
		}
		if parts[0] != "advice" || sensitive.MatchString(reason) {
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
	if open && q.Session == s.Session && q.RequestState == "asked" && q.Attempt == t.Attempt && (t.State == "running" || t.State == "waiting") {
		proposal, body, reason = propose(ctx, cfg, dir, q, t)
	}
	if ctx.Err() != nil {
		return
	}
	if body != "" {
		err := db.Write(ctx, func(tx *store.Tx) error {
			now, err := manualState(tx)
			if err != nil || now.Session != s.Session || child.Probe() != "live" {
				return context.Canceled
			}
			current, err := nextQuestion(tx)
			if err != nil {
				return err
			}
			if current != q {
				body = ""
				reason = "State changed during review"
			}
			return nil
		})
		if err != nil {
			return
		}
	}
	if body != "" && s.gate("task.send", t.ID, map[string]any{"caller": mainDriver.String(), "task": t.Ref, "body": body, "reply_to": q.Event}) != nil {
		body = ""
		reason = "Send interception refused or unavailable"
	}
	db.Write(ctx, func(tx *store.Tx) error {
		now, err := manualState(tx)
		if err != nil {
			return err
		}
		if now.Session != s.Session || now.PID != os.Getpid() || child.Probe() != "live" {
			return context.Canceled
		}
		current, err := nextQuestion(tx)
		if err != nil {
			return err
		}
		if current.Event != q.Event {
			return context.Canceled
		}
		task, err := coord.GetOwned(tx, mainDriver, t.Ref)
		if err != nil {
			return err
		}
		var pending bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM surface_inputs WHERE answered=0)`).Scan(&pending); err != nil {
			return err
		}
		settled := task.State == "waiting" && t.State == "running" && task.Revision == t.Revision+1
		if current != q || (!settled && (task.Revision != t.Revision || task.State != t.State)) || pending {
			body = ""
			reason = "State changed during review"
		}
		choice, action := "superseded", "none"
		open, err := coord.QuestionPending(tx, task, q.Event, q.rev())
		if err != nil {
			return err
		}
		if open && task.State != "closed" {
			if proposal != nil && current == q && !pending {
				// Claim and foreground invalidation race on the same directory entry.
				if os.Rename(answer, answer+".claimed") != nil {
					return context.Canceled
				}
				claimed, err := os.ReadFile(answer + ".claimed")
				if err != nil || string(claimed) != string(proposal) {
					return context.Canceled
				}
			}
			if body == "" {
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
	})
}
