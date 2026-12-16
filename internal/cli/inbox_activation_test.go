package cli

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"shephrd/internal/coord"
	"shephrd/internal/store"
)

func TestInboxActivation(t *testing.T) {
	for _, evidence := range []string{"none", "viewer", "read"} {
		t.Run(evidence, func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(home, "home.db")
			db, _ := seedViewer(t, path)
			exec := func(sql string) {
				t.Helper()
				if _, err := db.Exec(sql); err != nil {
					t.Fatal(err)
				}
			}
			exec(`DROP TRIGGER activate_inbox;
				DROP TABLE inbox_activation;

				DROP TABLE question_reviews;
				DROP TRIGGER changed_decision;
 DROP TRIGGER changed_closure;
 ALTER TABLE inbox_items DROP COLUMN archive_key;
 ALTER TABLE inbox_items DROP COLUMN archive_generation;
 DELETE FROM schema_migrations WHERE version BETWEEN 18 AND 20`)
			switch evidence {
			case "viewer":
				exec(`INSERT INTO inbox_viewers VALUES('existing','ssh','driver:main')`)
			case "read":
				exec(`UPDATE inbox_items SET read_rev='r101' WHERE id=39`)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			config := filepath.Join(home, "config.toml")
			if err := os.WriteFile(config, []byte("host='test'\ndriver='main'\nstore='"+path+"'\n"), 0600); err != nil {
				t.Fatal(err)
			}
			op := viewerClient{home: home}
			if code, _ := op.run(t.Context(), "inbox viewer issue local "+config, io.Discard); code == 0 {
				t.Fatal("issued into existing file")
			}
			db, err := store.Open(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			checkBoundary := func(want int) {
				t.Helper()
				var got, others int
				if err := db.QueryRow(`SELECT COALESCE((SELECT after_seq FROM inbox_activation WHERE driver='driver:main'),-1),
					(SELECT COUNT(*) FROM inbox_activation WHERE driver!='driver:main')`).Scan(&got, &others); err != nil || got != want || others != 0 {
					t.Fatalf("boundary: got %d want %d, other drivers %d: %v", got, want, others, err)
				}
			}
			boundary := 108
			if evidence == "none" {
				checkBoundary(-1)
				boundary = 109
			} else {
				checkBoundary(boundary)
			}
			exec(`INSERT INTO events(seq,name,task,caller,data,time) VALUES(109,'task.result',1,'test','{}','');
				INSERT INTO inbox_items(id,driver,task,event,state,created_at) VALUES(44,'driver:main',1,109,'pending','')`)
			var first viewerCredential
			if err := json.Unmarshal([]byte(op.check(t, "inbox viewer issue ssh", "")), &first); err != nil {
				t.Fatal(err)
			}
			checkBoundary(boundary)
			op.check(t, "inbox viewer revoke "+first.ID, "")
			exec(`INSERT INTO events(seq,name,task,caller,data,time) VALUES
				(110,'task.notify',1,'test','{}',''),(111,'task.progress',1,'test','{}',''),
				(112,'task.reply',1,'test','{"reply_to":107}','');
				INSERT INTO inbox_items(id,driver,task,event,state,created_at) VALUES
				(45,'driver:main',1,110,'acked',''),(46,'driver:main',1,111,'pending','')`)
			local := viewerClient{home: home, file: filepath.Join(home, "credential")}
			op.check(t, "inbox viewer issue local "+local.file, "")
			checkBoundary(boundary)
			checkView := func(marked bool) {
				t.Helper()
				var view coord.InboxSnapshot
				if err := json.Unmarshal([]byte(local.check(t, "inbox view", "")), &view); err != nil || len(view.Items) != 7 {
					t.Fatalf("history: %+v %v", view, err)
				}
				for _, item := range view.Items {
					read := item.ID == 39 && evidence == "read" || item.ID == 45 && marked
					unread := item.ID == 42 || item.ID == 44 && evidence != "none" || item.ID == 45 && !marked
					pending := item.ID != 40 && item.ID != 45
					if item.Unread == nil || *item.Unread != unread || item.Read != read || item.Pending != pending {
						t.Fatalf("want unread=%t read=%t pending=%t: %+v", unread, read, pending, item)
					}
				}
			}
			checkView(false)
			local.check(t, "inbox mark 45 read --rev r110", "")
			checkView(true)
		})
	}
}
