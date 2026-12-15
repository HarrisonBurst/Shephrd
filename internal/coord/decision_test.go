package coord

import (
	"shephrd/internal/store"
	"testing"
)

func TestClosedQuestion(t *testing.T) {
	f := newFixture(t)
	sub := f.must(f.create(main, NewTask{Role: "driver", Objective: "Review"}))
	req, err := Requests(f.db, sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.write(func(tx *store.Tx) error {
		if err := SetState(tx, "system", sub, "running", ""); err != nil {
			return err
		}
		_, err := RecordReport(tx, run(sub), sub, &Report{Kind: "question", Request: req[0].Seq, Body: "Approve?"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	item := snapshot(t, f.db).Items[0]
	route := func(c Caller, withdraw bool) error {
		return f.write(func(tx *store.Tx) error {
			_, err := RouteQuestion(tx, c, sub.Ref, item.Question, item.Rev, withdraw, "Obsolete")
			return err
		})
	}
	for _, c := range []Caller{run(sub), {Kind: "driver", Name: "other"}, {Kind: "operator", Operator: true}} {
		if err := route(c, false); kind(err) != "not_owner" {
			t.Fatalf("%v: %v", c, err)
		}
	}
	if err := route(main, false); err != nil {
		t.Fatal(err)
	}
	item = snapshot(t, f.db).Items[0]
	if err := f.write(func(tx *store.Tx) error {
		if _, err := AckItem(tx, main, item.ID); err != nil {
			return err
		}
		if err := MarkInboxRead(tx, main.String(), item.ID, item.Rev); err != nil {
			return err
		}
		if err := SetState(tx, "system", sub, "held", "stop"); err != nil {
			return err
		}
		return Close(tx, "system", sub, "cancelled")
	}); err != nil {
		t.Fatal(err)
	}
	if err := route(main, true); kind(err) != "stale_revision" {
		t.Fatal(err)
	}
	check := func(state string) {
		t.Helper()
		for _, i := range snapshot(t, f.db).Items {
			if i.Question == item.Question && i.Open && i.Closed && !i.Pending && i.Decision == state {
				item = i
				return
			}
		}
		t.Fatal(state)
	}
	check("awaiting_you")
	if err := route(main, true); err != nil {
		t.Fatal(err)
	}
	check("waiting_main")
	if err := route(main, false); kind(err) != "invalid_state" {
		t.Fatal(err)
	}
	var reason string
	if err := f.db.QueryRow("SELECT json_extract(data,'$.reason') FROM events WHERE name='task.withdrawn'").Scan(&reason); err != nil || reason != "Obsolete" {
		t.Fatalf("reason %q: %v", reason, err)
	}
}
