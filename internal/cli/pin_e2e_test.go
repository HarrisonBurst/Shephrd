package cli_test

import (
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

func TestLocalPiPin(t *testing.T) {
	pi := os.Getenv("SHEPHRD_TEST_PI")
	if !filepath.IsAbs(pi) {
		t.Skip("set SHEPHRD_TEST_PI")
	}
	for _, mode := range []string{"pin", "intent", "approval", "pause", "disconnect", "slot", "tui-manual", "tui", "tui-steer", "tui-inflight", "tui-idle", "tui-switch", "tui-disconnect", "tui-approval", "tui-persistent", "tui-local", "tui-local-second", "tui-local-register", "tui-local-crash", "tui-local-stale", "tui-local-stale-reverse", "tui-local-stale-delayed"} {
		t.Run(mode, func(t *testing.T) { testPin(t, pi, mode, "pin") })
	}
}
func TestLocalPiPartial(t *testing.T) {
	pi := os.Getenv("SHEPHRD_TEST_PI")
	if !filepath.IsAbs(pi) {
		t.Skip("set SHEPHRD_TEST_PI")
	}
	for _, mode := range []string{"pin", "pause", "disconnect", "tui", "tui-steer", "tui-approval", "invalid", "scope", "missing", "prior", "required"} {
		t.Run(mode, func(t *testing.T) { testPin(t, pi, mode, "partial") })
	}
}
func testPin(t *testing.T, pi, mode, lookup string) {
	env, _ := withHarness(t)
	env.AppendConfig("[main_pi]\nmodel = \"fixture/local\"")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "pi"), []byte(fmt.Sprintf(`#!/bin/sh
export PI_OFFLINE=1 PI_CODING_AGENT_DIR="$HOME/offline"
exec %q -e "$HOME/provider.ts" "$@"
`, pi)), 0700); err != nil {
		t.Fatal(err)
	}
	env.Path = append([]string{bin}, env.Path...)
	if err := os.WriteFile(filepath.Join(env.Home, "provider.ts"), []byte(`import {createAssistantMessageEventStream} from "@earendil-works/pi-ai";
import {execFileSync,spawnSync} from "node:child_process";
import {appendFileSync,existsSync} from "node:fs";
export default function(pi){
pi.on("before_agent_start",async event=>{
 if(event.prompt!=="DelayRequest")return;
 appendFileSync(process.env.HOME+"/delay","ready");
 while(!existsSync(process.env.HOME+"/resume"))await new Promise(resolve=>setTimeout(resolve,20));
});
const cost={input:0,output:0,cacheRead:0,cacheWrite:0};
pi.registerProvider("fixture",{api:"fixture-offline",baseUrl:"offline",apiKey:"offline",models:[{id:"local",name:"Local",reasoning:false,input:["text"],cost,contextWindow:128000,maxTokens:1024}],streamSimple(model,ctx){
const stream=createAssistantMessageEventStream(); const input=JSON.stringify(ctx.messages);
if("SHEPHRD_MAIN_TOKEN" in process.env) throw Error("unexpected driver token");
if(process.env.SHEPHRD_MAIN_SESSION || process.env.MANUAL_BIN){if(!pi.getActiveTools().includes("bash"))throw Error("missing bash "+pi.getActiveTools());}
else if(ctx.tools?.length) throw Error("not isolated");
appendFileSync(process.env.HOME+"/reviews",input+"\n");
const privateTurn=input.includes("Private advisory");
if(process.env.MANUAL_BIN || (input.includes("ManualDelegate") && !privateTurn && !existsSync(process.env.HOME+"/delegated"))){
 for(const name of ["First","Second"])execFileSync(process.env.MANUAL_BIN || "shephrd",["task","create","--repo","api","--objective",name]);
 appendFileSync(process.env.HOME+"/delegated","done");
}
if(!privateTurn && input.includes("CheckFence") && !existsSync(process.env.HOME+"/fenced")){
 const result=spawnSync("shephrd",["task","create","--repo","api","--objective","Denied"],{encoding:"utf8"});
 if(result.status!==1 || !result.stderr.includes("coordinator_owned")) throw Error("registration fence missing");
 appendFileSync(process.env.HOME+"/fenced","done");
}
const text=privateTurn&&input.includes("marker invalid")?'["approve","Publish now"]':privateTurn&&input.includes("Current driver progress")?(input.includes("Trace is optional")&&input.includes("3 timeouts")?'["partial","Logs support an interim count without trace"]':'["pause","Trace not clearly optional"]'):privateTurn&&input.includes("marker pause")?'["pause","Not needed"]':privateTurn?'["pin","Existing report only"]':"Foreground ready";
const message={role:"assistant",content:[{type:"text",text}],api:model.api,provider:model.provider,model:model.id,stopReason:"stop",timestamp:Date.now(),usage:{...cost,totalTokens:0,cost:{...cost,total:0}}};
if(!privateTurn && input.includes("ActiveRequest")){
 message.content[0].text="VisibleStart";
 stream.push({type:"start",partial:message});stream.push({type:"text_start",contentIndex:0,partial:message});stream.push({type:"text_delta",contentIndex:0,delta:"VisibleStart",partial:message});
 const timer=setInterval(()=>{if(!existsSync(process.env.HOME+"/finish"))return;clearInterval(timer);
 message.content[0].text+=" VisibleEnd";stream.push({type:"text_delta",contentIndex:0,delta:" VisibleEnd",partial:message});stream.push({type:"done",reason:"stop",message});stream.end()},20);return stream;
}
if(privateTurn && input.includes("marker tui-inflight")) {setInterval(()=>{},1000);return stream;}
if(privateTurn) Atomics.wait(new Int32Array(new SharedArrayBuffer(4)),0,0,1300);stream.push({type:"start",partial:message});stream.push({type:"done",reason:"stop",message});stream.end();return stream;}})}
`), 0600); err != nil {
		t.Fatal(err)
	}
	env.OK("task", "create", "--repo", "api", "--objective", "Research", "--deliverable", "report")
	args := []string{"task", "create", "--role", "driver", "--repo", "api", "--objective", "Study findings"}
	if lookup == "pin" {
		args = append(args, "--after", "t_1")
	} else {
		acceptance := "Count timeout events. Trace is optional."
		if mode == "pause" {
			acceptance = "Count timeout events and consider trace."
		}
		if mode == "required" {
			acceptance = "Count timeout events. Trace required before any findings."
		}
		args = append(args, "--acceptance", acceptance)
	}
	env.OK(args...)
	env.OK("task", "start", "t_1")
	env.WaitState("t_1", "done")
	id := env.OK("task", "show", "t_1")["artifact"].(map[string]any)["id"]
	env.OK("task", "deliver", "t_1")
	if lookup == "partial" {
		id = "Use report notify for supported interim findings only. State the unavailable optional check and limitations. Preserve all requirements and the original deliverable. This is not completion or approval. If uncertain, ask instead."
	}
	script := map[string][][]action{"t_2": {{{"wait": "go"}, {"report": []string{lookup}}, {"wait": "again"}, {"report": []string{lookup}}, {"report": []string{"question", "Approve publication?"}}, {"sleep": "60s"}}}}
	if lookup == "partial" && mode != "missing" {
		kind := "progress"
		if mode == "prior" {
			kind = "question"
		}
		script["t_2"][0] = append([]action{{"report": []string{kind, "Logs show 3 timeouts. Trace archive unavailable."}}}, script["t_2"][0]...)
	}
	if mode == "slot" {
		env.OK("task", "create", "--role", "driver", "--repo", "api", "--objective", "Other findings", "--after", "t_1")
		env.OK("task", "create", "--role", "driver", "--repo", "api", "--objective", "No report")
		script["t_2"] = [][]action{{{"wait": "go"}, {"report": []string{"pin"}}, {"wait": "again"}, {"report": []string{"note", "checkpoint"}}}, {{"sleep": "60s"}}}
		for _, task := range []string{"t_3", "t_4"} {
			script[task] = [][]action{{{"wait": task}, {"report": []string{"pin"}}, {"sleep": "60s"}}}
		}
	}
	if mode == "tui-persistent" {
		env.OK("task", "create", "--role", "driver", "--repo", "api", "--objective", "Other findings", "--after", "t_1")
		script["t_3"] = [][]action{{{"wait": "third"}, {"report": []string{"pin"}}, {"sleep": "60s"}}}
	}
	env.Script(script)
	if mode == "tui-persistent" {
		env.OK("task", "start", "t_3")
	}
	if mode == "slot" {
		env.OK("task", "start", "t_3")
		env.OK("task", "start", "t_4")
	}
	env.OK("task", "start", "t_2")
	if mode == "scope" {
		env.OK("task", "send", "t_2", "Additional request")
	}

	manual := strings.HasPrefix(mode, "tui-local")
	if !manual && mode != "tui-persistent" {
		env.OK("surface", "submit", "--thread", "room", "Foreground marker "+mode, "--as", "surface:larry")
	}
	if mode == "tui-persistent" {
		cmd := exec.CommandContext(t.Context(), filepath.Join(bin, "pi"), "-p", "--no-session", "--model", "fixture/local", "Manual")
		cmd.Dir = env.Home
		cmd.Env = []string{"HOME=" + env.Home, "MANUAL_BIN=" + env.Bin, "PATH=" + strings.Join(append(env.Path, os.Getenv("PATH")), ":")}
		for k, v := range env.Vars {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		if data, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("manual Pi: %v: %s", err, data)
		}
		env.OK("task", "show", "t_5")
	}
	if !manual {
		env.OK("main", "start")
	}
	stop := env.StartDaemon()

	db, err := sql.Open("sqlite", "file:"+filepath.Join(env.Home, ".local/state/shephrd/shephrd.db")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	signal := func(name string) {
		if err := os.WriteFile(filepath.Join(env.Home, ".fakeharness", name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	idle := func(turn float64) {
		env.Eventually("idle", func() bool {
			s := env.OK("main", "status")
			if s["state"] == "held" {
				t.Fatal(s)
			}
			return s["state"] == "idle" && s["turn"] == turn
		})
	}
	if !manual && mode != "tui-persistent" {
		idle(1)
	}
	if mode == "scope" || mode == "missing" || mode == "prior" {
		signal("go")
		env.Eventually("ineligible partial refused", func() bool {
			for _, c := range env.Calls() {
				if strings.Contains(fmt.Sprint(c["stderr"]), "partial_unavailable") {
					return true
				}
			}
			return false
		})
		var n int
		if err := db.QueryRow("SELECT count(*) FROM pin_reviews").Scan(&n); err != nil || n != 0 {
			t.Fatal(n, err)
		}
		return
	}
	if mode == "tui-manual" {
		stop()
		env.OK("surface", "submit", "--thread", "room", "New instructions", "--as", "surface:larry")
		env.OK("main", "reply", "2", "Manual answer")
		signal("go")
		env.Eventually("idle pin refused", func() bool {
			for _, c := range env.Calls() {
				if c["task"] == "t_2" && c["command"] != nil {
					if !strings.Contains(fmt.Sprint(c["stderr"]), "pin_unavailable") {
						t.Fatal(c["stdout"], c["stderr"])
					}
					return true
				}
			}
			return false
		})
	}
	if strings.HasPrefix(mode, "tui") {
		cmd := exec.CommandContext(t.Context(), "python3", "testdata/interactive.py", env.Bin, mode, id.(string), lookup)
		cmd.Dir = env.Home
		cmd.Args[1], _ = filepath.Abs(cmd.Args[1])
		cmd.Env = []string{"HOME=" + env.Home, "TERM=xterm-256color", "PATH=" + strings.Join(append(env.Path, os.Getenv("PATH")), ":")}
		for k, v := range env.Vars {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		if data, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, data)
		} else {
			t.Log(string(data))
		}
		if mode == "tui-manual" {
			submit := func(body string) { env.OK("surface", "submit", "--thread", "room", body, "--as", "surface:larry") }
			submit("Earlier")
			submit("Later")
			env.OK("main", "reply", "4", "Answered first")
			env.StartDaemon()
			idle(2)
			if env.OK("main", "status")["ready"] != false {
				t.Fatal("older input restored stale readiness")
			}
			submit("Fresh")
			idle(3)
			if env.OK("main", "status")["ready"] != true {
				t.Fatal("fresh foreground did not restore readiness")
			}
		}
		return
	}
	if mode == "slot" {
		stop()
		request := func(task, gate string) string {
			signal(gate)
			var result string
			env.Eventually(task, func() bool {
				for _, c := range env.Calls() {
					if c["task"] == task && c["command"] != nil {
						result = c["stdout"].(string) + c["stderr"].(string)
						return true
					}
				}
				return false
			})
			return result
		}
		if got := request("t_4", "t_4"); !strings.Contains(got, "pin_unavailable") {
			t.Fatal(got)
		}
		if got := request("t_2", "go"); !strings.Contains(got, "\"kind\":\"pin\"") {
			t.Fatal(got)
		}
		if got := request("t_3", "t_3"); !strings.Contains(got, "pin_unavailable") {
			t.Errorf("second lookup: %s", got)
		}
		var n int
		if err := db.QueryRow("SELECT (SELECT count(*) FROM pin_reviews)+(SELECT count(*) FROM events WHERE name='task.pin')").Scan(&n); err != nil || n != 2 {
			t.Fatalf("events and reservations: %d, %v", n, err)
		}
		env.StartDaemon()
		idle(2)
		signal("again")
		env.Eventually("driver continuation", func() bool { return len(callsFor(env, "t_2", 1)) == 1 })
		brief := callsFor(env, "t_2", 1)[0]["brief"].(string)
		if !strings.Contains(brief, "task.pin_answer on t_2 from driver:main: "+id.(string)+"\n") {
			t.Fatal(brief)
		}
		return
	}
	signal("go")
	reviews := func() string { d, _ := os.ReadFile(filepath.Join(env.Home, "reviews")); return string(d) }
	env.Eventually("private turn", func() bool { return strings.Contains(reviews(), "Private advisory") })
	turn := float64(2)
	if mode == "disconnect" {
		s := env.OK("main", "status")
		if s["kind"] != "pin" {
			t.Fatal(s)
		}
		turnDir := filepath.Dir(s["log"].(string))
		private := filepath.Join(turnDir, "session.jsonl")
		var digest string
		if err := db.QueryRow("SELECT snapshot FROM main_coordinator").Scan(&digest); err != nil {
			t.Fatal(err)
		}
		foreground := filepath.Join(filepath.Dir(turnDir), digest+".jsonl")
		before, err := os.ReadFile(foreground)
		if err != nil || len(before) == 0 {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(private); err != nil || !strings.HasPrefix(string(data), string(before)) {
			t.Fatal("missing private copy", err)
		}
		pid := int(s["pid"].(float64))
		if pid <= 1 {
			t.Fatal(pid)
		}
		if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		env.Eventually("held", func() bool { return env.OK("main", "status")["state"] == "held" })
		if _, err := os.Stat(private); err != nil {
			t.Fatal(err)
		}
		env.OK("main", "recover", "--evidence", "isolated supervisor stopped before advice")
		if _, err := os.Stat(private); !os.IsNotExist(err) {
			t.Fatal("private session survived recovery", err)
		}
		if data, err := os.ReadFile(foreground); err != nil || string(data) != string(before) {
			t.Fatal("foreground changed", err)
		}
	}
	if mode == "intent" {
		env.OK("surface", "submit", "--thread", "room", "stop", "--as", "surface:larry")
		turn++
	}
	if mode != "approval" {
		idle(turn)
		if lookup == "partial" {
			var open int
			if err := db.QueryRow("SELECT count(*) FROM requests WHERE task=2 AND state='open' AND result IS NULL").Scan(&open); err != nil || open != 1 {
				t.Fatal(open, err)
			}
		}
	}
	signal("again")
	env.Eventually("approval pending", func() bool {
		var count int
		return db.QueryRow(`SELECT count(*) FROM requests WHERE task=2 AND state='asked'`).Scan(&count) == nil && count == 1
	})
	idle(turn)
	items := env.OK("main", "decisions")["items"].([]any)
	if again := env.OK("main", "decisions")["items"]; !reflect.DeepEqual(items, again) {
		t.Fatal("decision retrieval changed history", items, again)
	}
	for _, item := range items {
		if reason, _ := item.(map[string]any)["reason"].(string); strings.TrimSpace(reason) == "" {
			t.Fatal("missing decision reason", item)
		}
	}
	var replies, lookups, pending int
	var response string
	if err := db.QueryRow(`SELECT count(*),COALESCE(max(json_extract(data,'$.body')),'') FROM events WHERE name=?`, "task."+lookup+"_answer").Scan(&replies, &response); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM events WHERE name=?`, "task."+lookup).Scan(&lookups); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM inbox_items i JOIN events e ON i.event=e.seq WHERE e.name='task.question' AND i.state='pending'`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if lookups != 1 || pending != 1 {
		t.Fatal(lookups, pending)
	}
	switch mode {
	case "pin":
		if replies != 1 || response != id || len(items) != 1 || items[0].(map[string]any)["action"] != id {
			t.Fatal(items, replies, response)
		}
	case "pause", "required":
		if replies != 0 || len(items) != 1 || items[0].(map[string]any)["choice"] != "pause" {
			t.Fatal(items)
		}
	default:
		if replies != 0 || len(items) != 0 {
			t.Fatal(items)
		}
	}
	if lookup == "partial" && (!strings.Contains(reviews(), "3 timeouts") || !strings.Contains(reviews(), "supported findings independent") || strings.Contains(reviews(), "Approve publication?")) {
		t.Fatal(reviews())
	}
	if strings.Count(reviews(), "Private advisory") != 1 || strings.Count(reviews(), "Foreground marker") != int(turn) {
		t.Fatal(reviews())
	}
}
