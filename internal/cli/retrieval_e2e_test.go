package cli_test

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestForegroundRetrievalIsReadOnly(t *testing.T) {
	env, _ := withHarness(t)
	env.Script(map[string][][]action{
		"t_1": {{{"report": []string{"result", "Checks passed"}}, {"report": []string{"note", "Done"}}}},
		"t_2": {{{"report": []string{"question", "Approve publication?"}}, {"report": []string{"note", "Waiting"}}}},
	})
	for i, state := range []string{"done", "waiting"} {
		id := fmt.Sprintf("t_%d", i+1)
		env.OK("task", "create", "--role", "driver", "--repo", "api", "--objective", "Review "+id)
		env.OK("task", "start", id)
		env.WaitState(id, state)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(env.Home, ".local/state/shephrd/shephrd.db")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	version := func() int {
		var n int
		if err := db.QueryRow("PRAGMA data_version").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := version()
	for range 2 {
		if tasks := env.OK("task", "list")["tasks"].([]any); len(tasks) != 2 {
			t.Fatal(tasks)
		}
		if events := env.OK("task", "show", "t_1")["events"]; !strings.Contains(fmt.Sprint(events), "Checks passed") {
			t.Fatal(events)
		}
		if items := env.OK("inbox")["items"].([]any); len(items) != 2 || !strings.Contains(fmt.Sprint(items), "Approve publication?") {
			t.Fatal(items)
		}
		if decisions := env.OK("main", "decisions")["items"].([]any); len(decisions) != 0 {
			t.Fatal(decisions)
		}
	}
	if version() != before {
		t.Fatal("retrieval committed a database change")
	}
}
