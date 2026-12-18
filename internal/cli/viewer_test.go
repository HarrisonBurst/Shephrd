package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"shephrd/internal/coord"
	"shephrd/internal/store"
)

func seedViewer(t *testing.T, path string) (*store.Store, coord.InboxSnapshot) {
	t.Helper()
	data, err := os.ReadFile("../coord/testdata/inbox-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture coord.InboxSnapshot
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for i, state := range []string{"running", "done", "held", "running"} {
		owner := "driver:main"
		if i == 3 {
			owner = "driver:other"
		}
		_, err = db.Exec(`INSERT INTO tasks(id,driver,root,depth,role,title,objective,acceptance,deliverable,host,harness,model,state,reason,attempt,revision,milestone,created_at,updated_at)
 VALUES(?1,?2,?1,0,'driver','','','','answer','test','','',?3,'',1,1,'','','')`, i+1, owner, state)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.Exec(`UPDATE tasks SET attempt=0 WHERE id IN (2,3);
 INSERT INTO attempts(task,n,host,harness,model,base,branch,workspace,workspace_state,session,created_at) VALUES(1,1,'test','','','','','','allocating','','');
 INSERT INTO runs(task,attempt,generation,token_hash,host,purpose,dir,liveness,from_seq,started_at,last_activity,exited_at)
 VALUES(1,1,1,'test','test','start','','exited',0,'','','then');
 UPDATE tasks SET run=1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	for i, item := range fixture.Items {
		task := []int{1, 2, 3, 1}[i]
		seq := 107 - 2*i
		body, err := json.Marshal(map[string]any{"body": item.Summary, "request": item.Request})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(`INSERT INTO events(seq,name,task,caller,data,time) VALUES(?,?,?,'test',?,?)`, seq, item.Event, task, string(body), item.Created); err != nil {
			t.Fatal(err)
		}
		state := "pending"
		if item.ID == 40 {
			state = "acked"
		}

		if _, err = db.Exec(`INSERT INTO inbox_items(id,driver,task,event,state,created_at) VALUES(?,'driver:main',?,?,?,?)`, item.ID, task, seq, state, item.Created); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.Exec(`INSERT INTO events(seq,name,task,caller,data,time) VALUES(108,'task.question',4,'test','{}','');
 INSERT INTO inbox_items(id,driver,task,event,state,created_at) VALUES(43,'driver:other',4,108,'pending','')`); err != nil {
		t.Fatal(err)
	}
	return db, fixture
}

type viewerClient struct{ home, file, forced, token, runToken, mainToken string }

func (c viewerClient) run(ctx context.Context, cmd string, out io.Writer) (int, string) {
	args := strings.Fields(cmd)
	env := map[string]string{"HOME": c.home, viewerFile: c.file, "SHEPHRD_CALL_TOKEN": c.token, "SHEPHRD_RUN_TOKEN": c.runToken, "SHEPHRD_MAIN_TOKEN": c.mainToken, "SHEPHRD_CONFIG": filepath.Join(c.home, "config.toml")}
	if c.forced != "" {
		body, _ := json.Marshal(Request{V: Protocol, Key: "same", Argv: args, CallToken: c.token, RunToken: c.runToken, MainToken: c.mainToken})
		env["SSH_ORIGINAL_COMMAND"] = string(body)
		args = []string{"serve", "--as", c.forced}
	}
	var stderr bytes.Buffer
	code := Main(ctx, args, iotest.ErrReader(io.ErrUnexpectedEOF), out, &stderr, func(k string) string { return env[k] })
	return code, stderr.String()
}
func (c viewerClient) check(t *testing.T, cmd, wantError string) string {
	t.Helper()
	var out bytes.Buffer
	code, detail := c.run(t.Context(), cmd, &out)
	if wantError == "" {
		if code != 0 || !json.Valid(out.Bytes()) || strings.Count(out.String(), "\n") != 1 {
			t.Fatalf("%s: %d %s %s", cmd, code, &out, detail)
		}
	} else if code == 0 || out.Len() != 0 || !strings.Contains(detail, `"kind":"`+wantError+`"`) {
		t.Fatalf("%s: want %s, got %d %s %s", cmd, wantError, code, &out, detail)
	}
	return out.String()
}
func TestLegacyViewerTransport(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("home='viewer-test'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const old = `{"version":1,"working":1,"items":[]}`
	if err := os.WriteFile(filepath.Join(home, "ssh"), []byte("#!/bin/sh\necho '"+old+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", home)
	c := viewerClient{home: home}
	if got := c.check(t, "inbox view", ""); got != old+"\n" {
		t.Fatal(got)
	}
}

func TestViewerLostMarkResponse(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("home='viewer-test'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "ssh"), []byte("#!/bin/sh\nprintf '%s\n' \"$@\" >> \"$HOME/calls\"\nexit 255\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", home)
	c := viewerClient{home: home}
	c.check(t, "inbox mark 42 read --rev -", "transport_failed")
	calls, err := os.ReadFile(filepath.Join(home, "calls"))
	args := strings.Split(strings.TrimSuffix(string(calls), "\n"), "\n")
	const options = "-o BatchMode=yes -o ConnectTimeout=10 -o StrictHostKeyChecking=yes -o ControlPath=none -o IdentitiesOnly=yes -o ForwardAgent=no -o ServerAliveInterval=15 -o ServerAliveCountMax=2 viewer-test"
	if err != nil || strings.Join(args[:len(args)-1], " ") != options {
		t.Fatalf("expected one restricted SSH call: %s %v", calls, err)
	}
	var req Request
	if err := json.Unmarshal([]byte(args[len(args)-1]), &req); err != nil || req.Key == "" || req.V != Protocol || hasToken(req) || strings.Join(req.Argv, " ") != "inbox mark 42 read --rev -" {
		t.Fatalf("unexpected viewer envelope: %s", calls)
	}
}

func TestInboxViewer(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "home.db")
	db, fixture := seedViewer(t, path)
	if _, err := db.Exec(`DROP TRIGGER invalidate_manual_pi;
 DROP TABLE manual_pi;
 DROP TABLE pin_reviews;
 ALTER TABLE main_coordinator DROP COLUMN pi_model;
 ALTER TABLE main_coordinator DROP COLUMN snapshot;
 ALTER TABLE main_coordinator DROP COLUMN interactive_snapshot;
 DROP TRIGGER invalidate_review;
 DROP TRIGGER disconnect_review;
 DROP TRIGGER record_delegation;
 DROP TABLE original_delegations;
 DROP TABLE main_review;
 DROP TABLE coordination_receipts;
 DROP TABLE inbox_viewers;
 DROP TABLE inbox_activation;

 DROP INDEX events_reply;
 ALTER TABLE inbox_items DROP COLUMN read_rev;
 DROP TABLE question_reviews;
 DROP TRIGGER changed_decision;
 DROP TRIGGER changed_closure;
 ALTER TABLE inbox_items DROP COLUMN archive_key;
 ALTER TABLE inbox_items DROP COLUMN archive_generation;
 DELETE FROM schema_migrations WHERE version BETWEEN 9 AND 20`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("host='test'\ndriver='main'\nstore='"+path+"'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	op := viewerClient{home: home}
	local := viewerClient{home: home, file: filepath.Join(home, "credential")}
	issue := func(s string) string {
		t.Helper()
		var v viewerCredential
		if err := json.Unmarshal([]byte(op.check(t, "inbox viewer issue "+s, "")), &v); err != nil || v.ID == "" {
			t.Fatalf("issue %v %v", v, err)
		}
		return v.ID
	}
	lid := issue("local " + local.file)
	sid := issue("ssh")
	db, err := store.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var migrated int
	if err := db.QueryRow("SELECT count(*) FROM schema_migrations WHERE version IN (9,10)").Scan(&migrated); err != nil || migrated != 2 {
		t.Fatalf("upgrade: %d %v", migrated, err)
	}
	local.check(t, "inbox mark 39 read --rev r101", "")
	ssh := viewerClient{home: home, forced: "viewer:" + sid}
	if list := op.check(t, "inbox viewer list", ""); !strings.Contains(list, lid) || !strings.Contains(list, sid) {
		t.Fatal(list)
	}
	for _, c := range []viewerClient{op, {home: home, forced: "viewer:" + lid}, {home: home, forced: "driver:main"}, {home: home, forced: "surface:phone"}} {
		c.check(t, "inbox view", "viewer_denied")
	}
	for _, c := range []viewerClient{ssh, local} {
		for _, tokens := range []viewerClient{{token: "mixed"}, {runToken: "mixed"}, {mainToken: "mixed"}} {
			tokens.home, tokens.file, tokens.forced = c.home, c.file, c.forced
			tokens.check(t, "inbox view", "viewer_denied")
		}
		for _, cmd := range []string{"inbox", "inbox ack 42", "inbox wait", "inbox mark 42 dismiss --rev r7", "inbox mark 42 read", "inbox view --after 0", "inbox viewer issue ssh", "main reply 42 yes", "task accept t_1", "task send t_1 yes", "task escalate t_1 7 --rev r7", "task withdraw t_1 7 obsolete --rev r7", "grant", "custom-plugin"} {
			c.check(t, cmd, "viewer_denied")
		}
		c.check(t, "inbox mark 43 read --rev r108", "not_found")
		c.check(t, "inbox mark 99 read --rev r7", "not_found")
		c.check(t, "inbox mark 42 read --rev r6", "stale_revision")
	}
	local.check(t, "inbox view --as driver:main", "viewer_denied")
	ssh.check(t, "inbox view --as driver:main", "usage")
	first := local.check(t, "inbox view", "")
	if !strings.Contains(first, `"read":false,"pending":true,"open":true`) || first != ssh.check(t, "inbox view", "") {
		t.Fatal(first)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	r, w := io.Pipe()
	defer r.Close()
	done := make(chan string, 1)
	go func() {
		code, detail := ssh.run(ctx, "inbox view --watch", w)
		w.Close()
		done <- fmt.Sprint(code, detail)
	}()
	reader := bufio.NewReader(r)
	next := func(want string) {
		t.Helper()
		if got, err := reader.ReadString('\n'); err != nil || got != want {
			t.Fatalf("watch %s %v want %s", got, err, want)
		}
	}
	next(first)
	checkCounts := func(active, unknown int) {
		t.Helper()
		for _, s := range []string{op.check(t, "task list --state running", ""), local.check(t, "inbox view", "")} {
			var v map[string]any
			if json.Unmarshal([]byte(s), &v) != nil || v["active_trees"] != float64(active) || v["unknown_trees"] != float64(unknown) {
				t.Fatalf("counts: %s", s)
			}
		}
	}
	checkCounts(0, 0)
	for _, s := range []string{op.check(t, "task list --state running", ""), op.check(t, "task show t_1", "")} {
		for _, field := range []string{`"state":"running"`, `"task_state":"open"`, `"execution_state":"idle"`} {
			if !strings.Contains(s, field) {
				t.Fatal(s)
			}
		}
	}
	if _, err := db.Exec(`UPDATE runs SET liveness='unknown', exited_at=NULL WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	checkCounts(0, 1)
	next(strings.Replace(first, `"unknown_trees":0`, `"unknown_trees":1`, 1))
	if _, err := db.Exec(`UPDATE runs SET liveness='exited', exited_at='then' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	next(first)
	mark := "inbox mark 42 read --rev r107"
	if local.check(t, mark, "") != ssh.check(t, mark, "") {
		t.Fatal("mark mismatch")
	}
	updated := strings.Replace(first, `"read":false`, `"read":true`, 1)
	next(updated)
	next(updated)
	op.check(t, "inbox viewer revoke "+sid, "")
	if _, err := reader.ReadByte(); err != io.EOF {
		t.Fatal(err)
	}
	if result := <-done; !strings.Contains(result, "viewer_denied") {
		t.Fatal(result)
	}
	ssh.check(t, mark, "viewer_denied")
	ssh.check(t, "inbox view", "viewer_denied")
	ssh.forced = "viewer:" + issue("ssh")
	if ssh.check(t, "inbox view", "") != updated {
		t.Fatal("replacement snapshot")
	}
	if _, err := db.Exec("UPDATE inbox_items SET state='acked' WHERE id=42"); err != nil {
		t.Fatal(err)
	}
	fixture.Main = true
	fixture.TreeCounts = &coord.TreeCounts{}
	fixture.Items[0].Question = 107
	fixture.Items[0].Decision = "waiting_main"
	for i := range fixture.Items {
		fixture.Items[i].Review = "none"
		fixture.Items[i].Unread = new(false)
	}
	want, err := json.Marshal(fixture)
	if err != nil || ssh.check(t, "inbox view", "") != string(want)+"\n" {
		t.Fatalf("fixture mismatch: %s %v", local.check(t, "inbox view", ""), err)
	}
	if _, err := db.Exec(`INSERT INTO events(name,task,caller,data,time) VALUES('task.reply',1,'driver:main','{"reply_to":107}','')`); err != nil {
		t.Fatal(err)
	}
	ssh.check(t, mark, "stale_revision")
	if _, err := db.Exec(`INSERT INTO tasks(id,parent,root,depth,role,title,objective,acceptance,deliverable,host,harness,model,state,reason,attempt,revision,milestone,created_at,updated_at)
 VALUES(5,1,1,1,'worker','private-child','','','answer','test','','','running','',1,1,'','','');
 INSERT INTO attempts(task,n,host,harness,model,base,branch,workspace,workspace_state,session,created_at) VALUES(5,1,'test','','','','','child','allocating','','');
 INSERT INTO runs(task,attempt,generation,token_hash,host,purpose,dir,liveness,from_seq,started_at,last_activity,pid,start_time,launch_state)
 VALUES(5,1,1,'child','test','start','','live',0,'','',123,'then','ready');
 UPDATE tasks SET run=2 WHERE id=5`); err != nil {
		t.Fatal(err)
	}
	checkCounts(1, 0)
	if s := ssh.check(t, "inbox view", ""); strings.Contains(s, "private-child") || strings.Contains(s, "t_5") || !strings.Contains(s, `"working":1`) {
		t.Fatal(s)
	}
	if s := op.check(t, "task show t_1", ""); !strings.Contains(s, `"execution_state":"running"`) {
		t.Fatal(s)
	}
	ssh.check(t, mark+"-resolved", "")
	if !strings.Contains(local.check(t, "inbox view", ""), `"read":true,"pending":false,"open":false`) {
		t.Fatal("resolved read not synced")
	}
	if err := os.Chmod(local.file, 0644); err != nil {
		t.Fatal(err)
	}
	local.check(t, "inbox view", "viewer_denied")
	if err := os.Chmod(local.file, 0600); err != nil {
		t.Fatal(err)
	}
	op.check(t, "inbox viewer revoke "+lid, "")
	local.check(t, mark, "viewer_denied")
}

func TestManualDecisions(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("host='test'\ndriver='main'\nstore='"+filepath.Join(home, "home.db")+"'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c := viewerClient{home: home}
	if !strings.Contains(c.check(t, "main decisions", ""), `"items":[]`) {
		t.Fatal("unexpected decisions")
	}
	c.file = filepath.Join(home, "credential")
	c.check(t, "main decisions", "viewer_denied")
}
