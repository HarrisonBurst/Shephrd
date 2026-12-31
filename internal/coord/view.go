package coord

import (
	"strconv"

	"shephrd/internal/fault"
	"shephrd/internal/store"
)

type InboxSnapshot struct {
	Main    bool `json:"main,omitempty"`
	Version int  `json:"version"`
	Working int  `json:"working"`
	*TreeCounts
	Items []Notification `json:"items"`
}

type Notification struct {
	ID       int64  `json:"id"`
	Rev      string `json:"rev"`
	Kind     string `json:"kind"`
	Task     string `json:"task"`
	Title    string `json:"title,omitempty"`
	Review   string `json:"review,omitempty"`
	Summary  string `json:"summary"`
	Read     bool   `json:"read"`
	Pending  bool   `json:"pending"`
	Open     bool   `json:"open"`
	Created  string `json:"created"`
	Event    string `json:"event"`
	Question int64  `json:"question,omitempty"`
	Decision string `json:"decision,omitempty"`
	Closed   bool   `json:"closed,omitempty"`
	Request  int64  `json:"request,omitempty"`
	Unread   *bool  `json:"unread,omitempty"`
}

func InboxView(q Querier, driver string) (InboxSnapshot, error) {
	view, err := inboxView(q, driver, nil)
	if err != nil {
		return InboxSnapshot{}, err
	}
	counts, err := DriverTreeCounts(q, driver)
	if err != nil {
		return InboxSnapshot{}, err
	}
	view.TreeCounts = &counts
	return view, nil
}

func inboxView(q Querier, driver string, id *int64) (InboxSnapshot, error) {
	rows, err := q.Query(`WITH decisions AS (
		SELECT i.id FROM inbox_items i JOIN events e ON e.seq = i.event
		WHERE i.driver = ?1 AND i.archive_key = '' AND e.name = 'task.question'
		AND NOT EXISTS (SELECT 1 FROM events r WHERE r.task = i.task AND r.name = 'task.reply'
			AND json_extract(r.data, '$.reply_to') = e.seq)
	), recent AS (
		SELECT id FROM inbox_items WHERE driver = ?1 AND state = 'acked' AND archive_key = '' AND id NOT IN decisions
		ORDER BY id DESC LIMIT 50
	), retained AS (
		SELECT id FROM inbox_items WHERE driver = ?1 AND state = 'pending'
		UNION SELECT id FROM decisions UNION SELECT id FROM recent
	), working AS (
		SELECT COUNT(*) AS n FROM tasks WHERE driver = ?1 AND state = 'running'
	)
	SELECT working.n, COALESCE(i.id, 0), COALESCE(i.task, 0), COALESCE(i.event, 0),
		COALESCE(i.state, ''), COALESCE(i.created_at, ''), COALESCE(i.read_rev, ''),
		COALESCE(t.title,''), CASE WHEN e.name IN ('task.pin','task.partial') THEN 'handled' WHEN q.event IS NULL THEN 'none' WHEN q.choice='' THEN 'busy' WHEN q.choice IN ('owner','complete') THEN 'main' ELSE 'handled' END,
		COALESCE(t.state='closed',false), COALESCE(route.seq,0), COALESCE(route.name,' '),
 COALESCE(i.id IN decisions, false), COALESCE(e.name, ''), COALESCE(json_extract(e.data, '$.request'), 0),
		COALESCE(json_extract(b.data, '$.body'), json_extract(e.data, '$.body'), json_extract(e.data, '$.reason'), ''),
		COALESCE((CASE WHEN e.name = 'task.question' THEN (
			SELECT MIN(seq) FROM events WHERE task = i.task AND name = 'task.reply' AND json_extract(data, '$.reply_to') = i.event
		) ELSE i.event END) > a.after_seq, false)
	FROM working LEFT JOIN retained ON true LEFT JOIN inbox_items i ON i.id = retained.id
	LEFT JOIN inbox_activation a ON a.driver = i.driver
	LEFT JOIN tasks t ON t.id=i.task
	LEFT JOIN question_reviews q ON q.event=i.event
 LEFT JOIN events e ON e.seq = i.event`+decisionJoin+`
	LEFT JOIN events b ON e.name = 'task.state' AND b.seq = e.seq - 1 AND b.task = i.task AND b.name = 'task.blocker'
	WHERE ?2 IS NULL OR i.id = ?2
	ORDER BY i.id DESC`, driver, id)
	if err != nil {
		return InboxSnapshot{}, err
	}
	defer rows.Close()
	view := InboxSnapshot{Main: driver == "driver:main", Version: 1, Items: []Notification{}}
	for rows.Next() {
		var item Notification
		var task, seq int64
		var state, readRev, action string
		var route int64
		var closed, afterActivation bool
		if err := rows.Scan(&view.Working, &item.ID, &task, &seq, &state, &item.Created, &readRev, &item.Title, &item.Review, &closed, &route, &action, &item.Open, &item.Event, &item.Request, &item.Summary, &afterActivation); err != nil {
			return InboxSnapshot{}, err
		}
		if item.ID == 0 {
			continue
		}
		if !view.Main {
			item.Title, item.Review = "", ""
		}
		item.Task = TaskRef(task)
		item.Pending = state == "pending"
		item.Rev = "r" + strconv.FormatInt(seq, 10)
		switch item.Event {
		case "task.question":
			item.Kind = "decision"
			item.Question, item.Closed = seq, closed
			item.Decision, item.Rev = decisionFacts(seq, route, action == "task.escalated", !item.Open, closed)
		case "task.result":
			item.Kind = "result"
		case "task.state", "run.liveness":
			item.Kind = "blocker"
		default:
			item.Kind = "update"
		}
		if item.Summary == "" {
			item.Summary = item.Event + ": " + item.Task
		}
		item.Read = readRev == item.Rev
		item.Unread = new(afterActivation && !item.Read && !item.Open && item.Event != "task.progress" && item.Event != "task.note")
		view.Items = append(view.Items, item)
	}
	return view, rows.Err()
}

func MarkInboxRead(tx *store.Tx, driver string, id int64, rev string) error {
	view, err := inboxView(tx, driver, &id)
	if err != nil {
		return err
	}
	if len(view.Items) == 0 {
		return fault.New("not_found", "no visible inbox item %d", id)
	}
	item := view.Items[0]
	if item.Rev != rev {
		return fault.New("stale_revision", "inbox item %d has changed", id)
	}
	if item.Read {
		return nil
	}
	_, err = tx.Exec(`UPDATE inbox_items SET read_rev = ? WHERE id = ? AND driver = ?`, rev, id, driver)
	return err
}
