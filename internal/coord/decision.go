package coord

import (
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"shephrd/internal/fault"
	"shephrd/internal/store"
)

const decisionJoin = ` LEFT JOIN events route ON route.seq = (
 SELECT d.seq FROM events d WHERE e.name = 'task.question' AND d.task = e.task
 AND d.caller = 'driver:main' AND d.name IN ('task.escalated','task.withdrawn')
 AND json_extract(d.data,'$.question') = e.seq ORDER BY d.seq DESC LIMIT 1) `

func decisionFacts(question, route int64, escalated, answered, closed bool) (string, string) {
	rev := decisionRev(question, route, closed && !answered)
	if answered {
		return "answered", rev + "-resolved"
	}
	if escalated {
		return "awaiting_you", rev
	}
	return "waiting_main", rev
}

func decisionRev(question, route int64, closed bool) string {
	rev := "r" + strconv.FormatInt(question, 10)
	if route != 0 {
		rev += "-d" + strconv.FormatInt(route, 10)
	}
	if closed {
		rev += "-closed"
	}
	return rev
}

func checkQuestion(tx *store.Tx, t *Task, question int64, rev string, reply bool) (int64, bool, error) {
	var request, route int64
	var escalated, answered bool
	err := tx.QueryRow(`SELECT COALESCE(json_extract(e.data,'$.request'),0), COALESCE(route.seq,0),
 COALESCE(route.name='task.escalated',false), EXISTS(SELECT 1 FROM events r WHERE r.task=e.task
 AND r.name='task.reply' AND json_extract(r.data,'$.reply_to')=e.seq)
 FROM events e`+decisionJoin+`WHERE e.seq=? AND e.task=? AND e.name='task.question'`, question, t.ID).Scan(&request, &route, &escalated, &answered)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, fault.New("invalid_reply", "%d is not a question on %s", question, t.Ref).WithNext("task", "show", t.Ref)
	}
	if err != nil {
		return 0, false, err
	}
	if answered {
		return 0, false, fault.New("invalid_reply", "question %d on %s is already answered", question, t.Ref)
	}
	if (!reply || route != 0 || rev != "") && rev != decisionRev(question, route, t.State == "closed") {
		return 0, false, fault.New("stale_revision", "question %d requires its current --rev", question).WithNext("inbox", "--all")
	}
	return request, escalated, nil
}

func QuestionPending(tx *store.Tx, t *Task, question int64, rev string) (bool, error) {
	_, _, err := checkQuestion(tx, t, question, rev, true)
	if err != nil {
		switch fault.As(err).Kind {
		case "invalid_reply", "stale_revision":
			return false, nil
		}
	}
	return err == nil, err
}

func RouteQuestion(tx *store.Tx, c Caller, ref string, question int64, rev string, withdraw bool, reason string) (int64, error) {
	if c.Kind != "driver" || c.Name != "main" {
		return 0, fault.New("not_owner", "only main can route a decision")
	}
	t, err := GetOwned(tx, c, ref)
	if err != nil {
		return 0, err
	}
	_, escalated, err := checkQuestion(tx, t, question, rev, false)
	if err != nil {
		return 0, err
	}
	if withdraw != escalated || (!withdraw && t.State == "closed") {
		return 0, fault.New("invalid_state", "cannot change escalation for question %d in its current state", question)
	}
	name := "task.escalated"
	data := map[string]any{"question": question, "rev": rev}
	if withdraw {
		if strings.TrimSpace(reason) == "" || len(reason) > MaxMessage {
			return 0, fault.New("usage", "withdrawal requires a nonblank reason of at most %d bytes", MaxMessage)
		}
		name = "task.withdrawn"
		data["reason"] = reason
	}
	return tx.Emit(name, c.String(), t.ID, t.Attempt, 0, data)
}
