package coord

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"shephrd/internal/store"
)

func snapshot(t *testing.T, q Querier) InboxSnapshot {
	t.Helper()
	v, err := InboxView(q, main.String())
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestInboxViewRead(t *testing.T) {
	f := newFixture(t)
	sub := f.must(f.create(main, NewTask{Role: "driver", Objective: "Review"}))
	req, err := Requests(f.db, sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	var question int64
	if err := f.write(func(tx *store.Tx) error {
		if err := SetState(tx, "system", sub, "running", ""); err != nil {
			return err
		}
		if _, err := RecordReport(tx, run(sub), sub, &Report{Kind: "progress", Body: "quiet"}); err != nil {
			return err
		}
		var err error
		question, err = RecordReport(tx, run(sub), sub, &Report{Kind: "question", Request: req[0].Seq, Body: "Proceed?"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	v := snapshot(t, f.db)
	if v.Version != 1 || v.Working != 1 || len(v.Items) != 1 {
		t.Fatalf("view: %+v", v)
	}
	item := v.Items[0]
	if !v.Main || item.Title != sub.Title || item.Review != "none" || !item.Pending || !item.Open || item.Read || item.Kind != "decision" || item.Summary != "Proceed?" || item.Request != req[0].Seq {
		t.Fatalf("question: %+v", item)
	}
	other, err := InboxView(f.db, "driver:other")
	if err != nil || other.Main || other.Working != 0 || other.Items == nil || len(other.Items) != 0 {
		t.Fatalf("other: %+v %v", other, err)
	}
	if _, err := f.db.Exec("INSERT INTO question_reviews(event, session) VALUES (?, 'fixture')", question); err != nil {
		t.Fatal(err)
	}
	for choice, want := range map[string]string{"": "busy", "owner": "main", "evidence": "handled", "advice": "handled"} {
		if _, err := f.db.Exec("UPDATE question_reviews SET choice=? WHERE event=?", choice, question); err != nil {
			t.Fatal(err)
		}
		if got := snapshot(t, f.db).Items[0].Review; got != want {
			t.Fatalf("review %q: %s", choice, got)
		}
	}
	if _, err := f.db.Exec("DELETE FROM question_reviews WHERE event=?", question); err != nil {
		t.Fatal(err)
	}
	mark := func(driver string) error {
		return f.write(func(tx *store.Tx) error { return MarkInboxRead(tx, driver, item.ID, item.Rev) })
	}
	if err := mark("driver:other"); kind(err) != "not_found" {
		t.Fatalf("scope: %v", err)
	}
	for range 2 {
		if err := mark(main.String()); err != nil {
			t.Fatal(err)
		}
	}
	second, err := store.Open(t.Context(), f.db.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	item.Read = true
	if got := snapshot(t, second).Items[0]; !reflect.DeepEqual(got, item) {
		t.Fatalf("shared mark: %+v", got)
	}
	if err := f.write(func(tx *store.Tx) error { _, err := AckItem(tx, main, item.ID); return err }); err != nil {
		t.Fatal(err)
	}
	item.Pending = false
	if got := snapshot(t, second).Items[0]; !reflect.DeepEqual(got, item) {
		t.Fatalf("ack: %+v", got)
	}
	if err := f.write(func(tx *store.Tx) error {
		if _, err := tx.Exec("INSERT INTO inbox_activation VALUES (?,?)", main.String(), question); err != nil {
			return err
		}
		_, err := Send(tx, main, sub, "Yes", question)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := mark(main.String()); kind(err) != "stale_revision" {
		t.Fatalf("stale: %v", err)
	}
	item = snapshot(t, second).Items[0]
	if item.Open || item.Read || !*item.Unread || item.Decision != "answered" {
		t.Fatalf("reply: %+v", item)
	}
	if err := mark(main.String()); err != nil {
		t.Fatal(err)
	}
	if err := f.write(func(tx *store.Tx) error {
		if err := SetState(tx, "system", sub, "held", "stop"); err != nil {
			return err
		}
		return Close(tx, "system", sub, "cancelled")
	}); err != nil {
		t.Fatal(err)
	}
	if got := snapshot(t, second).Items[0]; !got.Closed || got.Rev != item.Rev || !got.Read || *got.Unread {
		t.Fatalf("closed: %+v", got)
	}
}

func TestInboxViewRetention(t *testing.T) {
	f := newFixture(t)
	sub := f.must(f.create(main, NewTask{Role: "driver", Objective: "Review"}))
	if err := f.write(func(tx *store.Tx) error {
		for i := range 53 {
			name := "notify"
			if i == 1 {
				name = "question"
			}
			if i > 1 {
				name = "result"
			}
			if _, err := RecordReport(tx, run(sub), sub, &Report{Kind: name, Body: "Milestone"}); err != nil {
				return err
			}
			if i > 0 {
				if _, err := AckItem(tx, main, int64(i+1)); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	items := snapshot(t, f.db).Items
	if len(items) != 52 || items[0].ID != 53 || items[0].Kind != "result" || items[49].ID != 4 || !items[50].Open || items[50].Pending || !items[51].Pending || items[51].Kind != "update" {
		t.Fatalf("retained: %+v", items)
	}
	if err := f.write(func(tx *store.Tx) error { return MarkInboxRead(tx, main.String(), 3, "old") }); kind(err) != "not_found" {
		t.Fatalf("expired: %v", err)
	}
}

func TestInboxViewFixture(t *testing.T) {
	data, err := os.ReadFile("testdata/inbox-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var v InboxSnapshot
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var want, got any
	if json.Unmarshal(data, &want) != nil || json.Unmarshal(out, &got) != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("fixture round trip: %s", out)
	}
}
