package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"shephrd/internal/coord"
	"shephrd/internal/store"
	"strings"
	"testing"
)

func archiveHome(t *testing.T) (viewerClient, *store.Store, func(string, ...any)) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "home.db")
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("host='test'\ndriver='main'\ndata_dir='"+home+"'\nstore='"+path+"'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return viewerClient{home: home}, db, func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
}

const archiveRoot = `INSERT OR IGNORE INTO tasks(id,driver,root,depth,role,title,objective,acceptance,deliverable,host,harness,model,state,reason,attempt,revision,milestone,created_at,updated_at)
VALUES(?1,'driver:main',?1,0,'driver','','','','answer','test','','',?2,'',1,1,'','','')`

func archiveDigest(t *testing.T, c viewerClient, cmd string) string {
	var p archivePlan
	if err := json.Unmarshal([]byte(c.check(t, cmd, "")), &p); err != nil || p.Digest == "" {
		t.Fatal(err)
	}
	return cmd + " --apply " + p.Digest
}
func TestArchiveWaitingMain(t *testing.T) {
	c, db, exec := archiveHome(t)
	var ids []string
	for _, s := range []struct {
		task      int
		state     string
		request   int
		status    string
		questions []int
	}{
		{1, "running", 1, "answered", []int{100}},
		{1, "running", 2, "answered", []int{200}},
		{1, "running", 3, "answered", []int{300}},
		{1, "running", 4, "answered", []int{400, 401}},
		{1, "running", 5, "asked", []int{500, 501, 502, 503, 504}},
		{1, "running", 6, "answered", []int{600}},
		{1, "running", 7, "answered", []int{700, 701, 702}},
		{1, "running", 8, "answered", []int{800}},
		{1, "running", 9, "answered", []int{900}},
		{1, "running", 10, "answered", []int{1000, 1001, 1002}},
		{1, "running", 11, "asked", []int{1100, 1101}},
		{1, "running", 12, "answered", []int{1200}},
		{1, "running", 13, "answered", []int{1300, 1301, 1302}},
		{1, "running", 14, "answered", []int{1400}},
		{1, "running", 15, "asked", []int{1500}},
		{1, "running", 16, "answered", []int{1600}},
		{1, "running", 17, "open", []int{1700, 1701}},
		{1, "running", 18, "asked", []int{1800}},
		{1, "running", 19, "answered", []int{1900}},
		{1, "running", 20, "open", []int{2000}},
		{1, "running", 21, "answered", []int{2100, 2101, 2102}},
		{1, "running", 22, "asked", []int{2200, 2201}},
		{1, "running", 23, "open", []int{2300}},
		{1, "running", 24, "answered", []int{2400}},
		{1, "running", 25, "asked", []int{2500}},
		{1, "running", 26, "answered", []int{2600, 2601}},
		{1, "running", 27, "asked", []int{2700}},
		{1, "running", 28, "asked", []int{2800}},
		{1, "running", 29, "asked", []int{2900}},
		{1, "running", 30, "answered", []int{3000}},
		{1, "running", 31, "answered", []int{3100}},
		{1, "running", 32, "answered", []int{3200}},
		{1, "running", 33, "answered", []int{3300}},
		{1, "running", 34, "open", []int{3400}},
		{2, "held", 35, "answered", []int{3500}},
		{3, "done", 36, "answered", []int{3600}},
		{3, "done", 37, "answered", []int{3700}},
		{4, "held", 38, "answered", []int{3800}},
		{4, "held", 39, "answered", []int{3900, 3901}},
		{4, "held", 40, "answered", []int{4000}},
		{4, "held", 41, "answered", []int{4100, 4101, 4102, 4103}},
		{4, "held", 42, "answered", []int{4200}},
		{4, "held", 43, "answered", []int{4300, 4301, 4302, 4303, 4304, 4305, 4306, 4307, 4308, 4309}},
		{4, "held", 44, "open", []int{4400}},
		{5, "closed", 45, "answered", []int{4500}},
		{5, "closed", 46, "answered", []int{4600}},
		{6, "running", 47, "answered", []int{4700}},
		{6, "running", 48, "asked", []int{4800}},
		{7, "held", 49, "open", []int{4900, 4901, 4902}},
		{7, "held", 50, "answered", []int{5000}},
		{7, "held", 51, "asked", []int{5100}},
		{8, "running", 52, "answered", []int{5200}},
	} {
		exec(archiveRoot, s.task, s.state)
		exec(`INSERT INTO requests(task,seq,state) VALUES(?,?,?)`, s.task, s.request, s.status)
		for _, q := range s.questions {
			exec(`INSERT INTO events(seq,name,task,caller,data,time) VALUES(?,'task.question',?,'worker',?,'')`, q, s.task, fmt.Sprintf(`{"request":%d,"body":"question"}`, s.request))
			exec(`INSERT INTO inbox_items(driver,task,event,state,created_at) VALUES('driver:main',?,?,'acked','')`, s.task, q)
			ids = append(ids, fmt.Sprint(len(ids)+1))
		}
	}
	view := func(n int) coord.InboxSnapshot {
		v, err := coord.InboxView(db, "driver:main")
		if err != nil || len(v.Items) != n {
			t.Fatalf("view: %d want %d: %v", len(v.Items), n, err)
		}
		return v
	}
	before := view(84)
	original := c.check(t, "inbox --all", "")
	if strings.Count(original, `"task_state":"held"`) != 26 || strings.Count(original, `"task_state":"closed"`) != 2 || strings.Count(original, `"decision":"waiting_main"`) != 84 {
		t.Fatal("shape")
	}
	args := " " + strings.Join(ids, " ")
	apply := archiveDigest(t, c, "inbox archive"+args)
	c.check(t, apply, "")
	view(0)
	if original != c.check(t, "inbox archived", "") || !strings.Contains(c.check(t, "inbox --all", ""), `"items":[]`) {
		t.Fatal("archive mismatch")
	}
	c.check(t, archiveDigest(t, c, "inbox unarchive"+args), "")
	if !reflect.DeepEqual(before, view(84)) || c.check(t, "inbox --all", "") != original {
		t.Fatal("restoration changed history")
	}
	c.check(t, apply, "stale_revision")
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM events`).Scan(&count); err != nil || count != 84 {
		t.Fatal(count, err)
	}
	t.Log("84 waiting_main across 52 requests, 26 held, 2 closed: active 84 -> 0 -> 84, unchanged history")
}
func TestArchiveRelease(t *testing.T) {
	for _, tc := range []struct{ name, reason string }{{"safe", "released"}, {"dirty", "empty"}, {"shared", "shared or unresolved"}, {"held", "task is held"}, {"live", "execution"}, {"missing exit", "execution"}, {"pending launch", "execution"}, {"older pending", "receipt"}, {"wake", "wake"}, {"review", "review"}, {"foreign", "identity"}} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, exec := archiveHome(t)
			path := filepath.Join(c.home, "workspaces", "general", "t_1-1")
			if tc.name == "foreign" {
				path += "-other"
			}
			if err := os.MkdirAll(path, 0700); err != nil {
				t.Fatal(err)
			}
			exec(archiveRoot, 1, "closed")
			exec(`INSERT INTO requests VALUES(1,1,'answered',NULL);
 INSERT INTO events(seq,name,task,caller,data,time) VALUES(2,'task.question',1,'worker','{"request":1}','');
 INSERT INTO inbox_items(driver,task,event,state,created_at) VALUES('driver:main',1,2,'acked','')`)
			exec(`INSERT INTO attempts(task,n,host,harness,model,base,branch,workspace,workspace_state,session,created_at) VALUES(1,1,'test','','','','',?,'held','','')`, path)
			exec(`INSERT INTO runs(task,attempt,generation,token_hash,host,purpose,dir,liveness,from_seq,started_at,last_activity,launch_state,launch_state_at,exited_at,exit_status,pid,start_time) VALUES(1,1,1,'a','test','start','','exited',0,'now','now','ready','now','now',0,123,'start'); UPDATE tasks SET run=1`)
			switch tc.name {
			case "missing exit":
				exec("UPDATE runs SET exited_at=NULL")
			case "pending launch":
				exec("UPDATE runs SET launch_state='pending'")
			case "older pending":
				exec(`INSERT INTO runs(task,attempt,generation,token_hash,host,purpose,dir,liveness,from_seq,started_at,last_activity,launch_state) VALUES(1,1,0,'b','test','start','','exited',0,'now','now','pending')`)
			case "wake":
				exec("UPDATE tasks SET wake_at='later'")
			case "review":
				exec("INSERT INTO pin_reviews(task,event,binding) VALUES(1,2,'pending')")
			case "dirty":
				if err := os.WriteFile(filepath.Join(path, ".private"), []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			case "shared":
				exec(`INSERT INTO requests VALUES(1,3,'open',NULL)`)
			case "held":
				exec(`UPDATE tasks SET state='held'`)
			case "live":
				exec("UPDATE runs SET liveness='unknown'")
			}
			got := c.check(t, archiveDigest(t, c, "inbox archive 1"), "")
			_, err := os.Stat(path)
			if !strings.Contains(got, tc.reason) || os.IsNotExist(err) != (tc.name == "safe") {
				t.Fatal(got, err)
			}
			t.Log(got)
		})
	}
}
func TestArchiveDrift(t *testing.T) {
	c, db, exec := archiveHome(t)
	exec(archiveRoot, 1, "running")
	exec(`INSERT INTO events(seq,name,task,caller,data,time) VALUES(1,'task.question',1,'worker','{}',''),(2,'task.question',1,'worker','{}','');
 INSERT INTO inbox_items(driver,task,event,state,created_at) VALUES('driver:main',1,1,'acked',''),('driver:main',1,2,'pending','')`)
	c.check(t, "inbox archive 1 2", "archive_protected")
	apply := archiveDigest(t, c, "inbox archive 1")
	exec(`UPDATE tasks SET revision=2`)
	c.check(t, apply, "stale_revision")
	c.check(t, archiveDigest(t, c, "inbox archive 1"), "")
	v, err := coord.InboxView(db, "driver:main")
	if err != nil || len(v.Items) != 1 || v.Items[0].ID != 2 {
		t.Fatal(v, err)
	}
	exec(`INSERT INTO events(name,task,caller,data,time) VALUES('task.escalated',1,'driver:main','{"question":1}','')`)
	c.check(t, "inbox archive 1", "archive_protected")
	v, err = coord.InboxView(db, "driver:main")
	if err != nil || len(v.Items) != 2 || v.Items[1].Decision != "awaiting_you" {
		t.Fatal(v, err)
	}
}
