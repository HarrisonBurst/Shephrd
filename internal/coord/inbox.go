package coord

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"

	"shephrd/internal/fault"
	"shephrd/internal/store"
)

type Item struct {
	Question  int64               `json:"question,omitempty"`
	Decision  string              `json:"decision,omitempty"`
	Rev       string              `json:"rev,omitempty"`
	ID        int64               `json:"id"`
	Driver    string              `json:"driver"`
	TaskID    int64               `json:"-"`
	Task      string              `json:"task"`
	TaskTitle string              `json:"title"`
	TaskState string              `json:"task_state"`
	Reason    string              `json:"reason,omitempty"`
	Event     store.Event         `json:"event"`
	State     string              `json:"state"`
	AckedBy   string              `json:"acked_by,omitempty"`
	Delivery  Delivery            `json:"delivery"`
	Created   string              `json:"created"`
	Next      map[string][]string `json:"next"`
}

type Delivery struct {
	State    string `json:"state,omitempty"`
	Attempts int    `json:"attempts"`
	Detail   string `json:"detail,omitempty"`
	Next     string `json:"next,omitempty"`
}

// AddItem records that a driver's root task needs its attention.
func AddItem(tx *store.Tx, driver string, t *Task, seq int64) error {
	result, err := tx.Exec(`INSERT OR IGNORE INTO inbox_items (driver, task, event, state, created_at) VALUES (?, ?, ?, 'pending', ?)`,
		driver, t.ID, seq, store.Timestamp(tx.Now))
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return nil
	}
	id, err := result.LastInsertId()
	if err != nil {
		return err
	}
	_, err = tx.Emit("inbox.added", "system", t.ID, 0, 0, map[string]any{"driver": driver, "item": id, "task": t.Ref, "event": seq})
	return err
}

func AckItem(tx *store.Tx, c Caller, id int64) (*Item, error) {
	items, err := Items(tx, `i.id = ? AND i.driver = ?`, id, c.String())
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fault.New("not_found", "no inbox item %d belongs to %s", id, c).WithNext("inbox")
	}
	item := items[0]
	if item.State == "acked" {
		return item, nil
	}
	if err := ack(tx, item, c.String(), false); err != nil {
		return nil, err
	}
	item.State, item.AckedBy = "acked", c.String()
	return item, nil
}

func AckRecoveredMainItem(tx *store.Tx, id int64) error {
	items, err := Items(tx, `i.id = ? AND i.driver = 'driver:main'`, id)
	if err != nil {
		return err
	}
	if len(items) != 1 {
		return fault.New("not_found", "no main inbox item %d", id)
	}
	if items[0].State == "acked" {
		return nil
	}
	return ack(tx, items[0], "operator", false)
}

// AckTask acknowledges a closing task's pending items for its driver.
func AckTask(tx *store.Tx, t *Task) error {
	items, err := Items(tx, `i.task = ? AND i.state = 'pending'`, t.ID)
	if err != nil {
		return err
	}
	for _, item := range items {
		if err := ack(tx, item, "system", true); err != nil {
			return err
		}
	}
	return nil
}

func ack(tx *store.Tx, item *Item, by string, system bool) error {
	if _, err := tx.Exec(`UPDATE inbox_items SET state = 'acked', acked_by = ?, acked_at = ? WHERE id = ?`, by, store.Timestamp(tx.Now), item.ID); err != nil {
		return err
	}
	_, err := tx.Emit("inbox.acked", by, item.TaskID, 0, 0, map[string]any{"driver": item.Driver, "item": item.ID, "system": system})
	return err
}

func Items(q Querier, where string, args ...any) ([]*Item, error) {
	rows, err := q.Query(`SELECT i.id, i.driver, i.task, t.title, t.state, t.reason, i.state, i.acked_by, i.delivery, i.delivery_attempts,
		i.delivery_detail, COALESCE(i.next_delivery, ''), i.created_at, e.seq, e.name, e.time, COALESCE(e.attempt, 0), COALESCE(e.run, 0), e.caller, e.data,
 COALESCE(route.seq,0),COALESCE(route.name='task.escalated',false),
 e.name='task.question' AND EXISTS(SELECT 1 FROM events r WHERE r.task=e.task AND r.name='task.reply' AND json_extract(r.data,'$.reply_to')=e.seq)
		FROM inbox_items i JOIN tasks t ON t.id = i.task JOIN events e ON e.seq = i.event`+decisionJoin+` WHERE `+where+` ORDER BY i.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []*Item{}
	for rows.Next() {
		var item Item
		var data string
		var route int64
		var escalated, answered bool
		if err := rows.Scan(&item.ID, &item.Driver, &item.TaskID, &item.TaskTitle, &item.TaskState, &item.Reason, &item.State, &item.AckedBy,
			&item.Delivery.State, &item.Delivery.Attempts, &item.Delivery.Detail, &item.Delivery.Next, &item.Created,
			&item.Event.Seq, &item.Event.Name, &item.Event.Time, &item.Event.Attempt, &item.Event.Run, &item.Event.Caller, &data, &route, &escalated, &answered); err != nil {
			return nil, err
		}
		item.Task = TaskRef(item.TaskID)
		item.Event.Task, item.Event.TaskID, item.Event.Data = item.Task, item.TaskID, json.RawMessage(data)
		id := strconv.FormatInt(item.ID, 10)
		item.Next = map[string][]string{
			"read": {"shephrd", "task", "show", item.Task},
			"ack":  {"shephrd", "inbox", "ack", id},
		}
		if item.Event.Name == "task.question" {
			item.Question = item.Event.Seq
			item.Decision, item.Rev = decisionFacts(item.Question, route, escalated, answered, item.TaskState == "closed")
			if !answered && item.TaskState != "closed" {
				item.Next["reply"] = []string{"shephrd", "task", "send", item.Task, "-", "--reply-to", strconv.FormatInt(item.Event.Seq, 10), "--rev", item.Rev}
			}
		}
		items = append(items, &item)
	}
	return items, rows.Err()
}

func lastSeq(tx *store.Tx, task int64) (int64, error) {
	var seq sql.NullInt64
	err := tx.QueryRow(`SELECT MAX(seq) FROM events WHERE task = ?`, task).Scan(&seq)
	if err == nil && !seq.Valid {
		err = errors.New("task has no events")
	}
	return seq.Int64, err
}
