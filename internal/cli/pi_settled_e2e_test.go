package cli_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"shephrd/internal/testkit"
)

func TestPiWorkerSettledWithOwnerMessage(t *testing.T) {
	env := withHerdr(t)
	env.AppendConfig("[timeouts]\nsettle = \"500ms\"")
	const message = "Approval received; continue from the draft"
	env.Script(map[string][][]action{"t_1": {
		{{"write": map[string]string{"draft.txt": "uncommitted work"}}, {"report": []string{"progress", "Draft ready"}}, {"pi_event": "agent_settled"}},
		{{"git": []string{"add", "draft.txt"}}, {"git": []string{"commit", "-m", "Finish draft"}}, {"report": []string{"result", "Finished"}}, {"pi_event": "agent_settled"}},
	}})
	env.OK("task", "create", "--repo", "api", "--harness", "pi", "--objective", "Draft the change")
	env.OK("task", "start", "t_1")
	env.StartDaemon()
	env.Eventually("Pi to settle after reporting only progress", func() bool {
		return slices.ContainsFunc(env.Calls(), func(call map[string]any) bool { return call["pi_event"] == "agent_settled" })
	})
	env.OK("task", "send", "t_1", message)
	if shown := env.OK("task", "show", "t_1"); !slices.ContainsFunc(shown["events"].([]any), func(v any) bool {
		e := v.(map[string]any)
		return e["name"] == "task.message" && e["data"].(map[string]any)["body"] == message
	}) {
		t.Fatalf("owner message was not durable: %v", shown)
	}
	t.Logf("after settlement and send: %v", env.OK("task", "log", "t_1")["run"])
	env.Eventually("the queued owner message to reach a continuation", func() bool { return len(callsFor(env, "t_1", 1)) == 1 })
	waitStateFromDaemon(t, env, "t_1", "done")
	first, second := callsFor(env, "t_1", 0)[0], callsFor(env, "t_1", 1)[0]
	if first["cwd"] != second["cwd"] || !strings.Contains(second["brief"].(string), message) || strings.Count(second["brief"].(string), message) != 1 || len(callsFor(env, "t_1", 2)) != 0 {
		t.Fatalf("unexpected continuation: %v", second["brief"])
	}
	checkPiSessionReused(t, first, second)
	if run := env.OK("task", "log", "t_1")["run"].(map[string]any); run["purpose"] != "continue" {
		t.Fatalf("owner wake did not use a continuation: %v", run)
	}
	if out := env.OK("task", "show", "t_1"); out["artifact"].(map[string]any)["text"] != "Finished" {
		t.Fatalf("unexpected sealed artifact: %v", out["artifact"])
	}
	if !strings.Contains(second["brief"].(string), "ended without reporting") {
		t.Fatal("owner continuation lacked the missing-report reminder")
	}
}

func checkPiSessionReused(t *testing.T, first, second map[string]any) {
	t.Helper()
	firstArgs, secondArgs := toStrings(first["args"]), toStrings(second["args"])
	if i, j := slices.Index(firstArgs, "--session-id"), slices.Index(secondArgs, "--session-id"); i < 0 || j < 0 || firstArgs[i+1] != secondArgs[j+1] {
		t.Fatalf("session not reused: %v, %v", firstArgs, secondArgs)
	}
}

func TestPiDriverSettledWithQueuedRequests(t *testing.T) {
	env := withHerdr(t)
	env.AppendConfig("[timeouts]\nsettle = \"500ms\"")
	settled := action{"pi_event": "agent_settled"}
	env.Script(map[string][][]action{"t_1": {
		{{"pi_event": "agent_end"}, {"wait": "first"}, settled},
		{{"wait": "second"}, settled},
		{{"report": []string{"note", "Waiting for children"}}, settled},
	}})
	env.OK("task", "create", "--role", "driver", "--repo", "api", "--harness", "pi", "--objective", "Review")
	env.OK("task", "start", "t_1")
	env.StartDaemon()
	release := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(env.Home, ".fakeharness", name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env.Eventually("intermediate Pi event", func() bool {
		return slices.ContainsFunc(env.Calls(), func(call map[string]any) bool { return call["pi_event"] == "agent_end" })
	})
	env.OK("task", "send", "t_1", "Review the update")
	if run := env.OK("task", "log", "t_1")["run"].(map[string]any); run["generation"] != float64(1) || run["liveness"] != "live" {
		t.Fatalf("interrupted active turn: %v", run)
	}
	release("first")
	env.Eventually("queued driver continuation", func() bool { return len(callsFor(env, "t_1", 1)) == 1 })
	first, second := callsFor(env, "t_1", 0)[0], callsFor(env, "t_1", 1)[0]
	brief := second["brief"].(string)
	if first["cwd"] != second["cwd"] || !strings.Contains(brief, "Review the update") || !strings.Contains(brief, "checkpoint alone") {
		t.Fatalf("unexpected continuation: %v", second["brief"])
	}
	checkPiSessionReused(t, first, second)
	env.OK("task", "send", "t_1", "Keep this pending")
	release("second")
	if task := waitStateFromDaemon(t, env, "t_1", "held"); task["reason"] != "no_report" {
		t.Fatalf("unexpected hold: %v", task)
	}
	if run := env.OK("task", "log", "t_1")["run"].(map[string]any); run["purpose"] != "continue" || run["attempt"] != float64(1) || run["generation"] != float64(2) || run["pi_settled"] != true || run["turn_reported"] != false {
		t.Fatalf("expected one unreported continuation: %v", run)
	}
	env.OK("task", "resume", "t_1")
	waitStateFromDaemon(t, env, "t_1", "running")
	if calls := callsFor(env, "t_1", 2); len(calls) != 1 || !strings.Contains(calls[0]["brief"].(string), "Keep this pending") {
		t.Fatalf("pending request missing on explicit resume: %v", calls)
	}
	if run := env.OK("task", "log", "t_1")["run"].(map[string]any); run["purpose"] != "resume" || run["turn_reported"] != true {
		t.Fatalf("expected checkpoint on explicit resume: %v", run)
	}
	if requests := env.OK("task", "show", "t_1")["requests"].([]any); len(requests) != 3 {
		t.Fatalf("unexpected requests: %v", requests)
	}
}

func TestPiDriverSettledNeedsOnlyCheckpointAfterAnswer(t *testing.T) {
	env := withHerdr(t)
	settled := action{"pi_event": "agent_settled"}
	env.Script(map[string][][]action{"t_1": {
		{{"report": []string{"result", "Reviewed"}}, settled},
		{{"report": []string{"note", "All answered"}}, settled},
	}})
	env.OK("task", "create", "--role", "driver", "--repo", "api", "--harness", "pi", "--objective", "Review")
	env.OK("task", "start", "t_1")
	env.StartDaemon()
	waitStateFromDaemon(t, env, "t_1", "running")
	if run := env.OK("task", "log", "t_1")["run"].(map[string]any); run["pi_settled"] != true || run["turn_reported"] != false || run["generation"] != float64(1) {
		t.Fatalf("answer alone closed the turn: %v", run)
	}
	request := func() map[string]any { return env.OK("task", "show", "t_1")["requests"].([]any)[0].(map[string]any) }
	answer := request()["result"]
	agePiExit(t, env)
	waitStateFromDaemon(t, env, "t_1", "done")
	if run := env.OK("task", "log", "t_1")["run"].(map[string]any); run["purpose"] != "nudge" || run["generation"] != float64(2) || run["turn_reported"] != true || answer == nil || request()["result"] != answer {
		t.Fatalf("checkpoint did not preserve the answer: %v", run)
	}
	brief := callsFor(env, "t_1", 1)[0]["brief"].(string)
	if !strings.Contains(brief, "Do not repeat") || !strings.Contains(brief, "checkpoint alone") {
		t.Fatalf("unsafe recovery reminder: %s", brief)
	}
}

func TestPiWorkerSettledRecoveryIsBounded(t *testing.T) {
	for _, ownerInput := range []bool{false, true} {
		name, purpose := "no input", "nudge"
		if ownerInput {
			name, purpose = "owner input after exit", "continue"
		}
		t.Run(name, func(t *testing.T) {
			env := withHerdr(t)
			env.AppendConfig("[timeouts]\nsettle = \"500ms\"")
			settled := action{"pi_event": "agent_settled"}
			env.Script(map[string][][]action{"t_1": {{settled, settled}, {settled}}})
			env.OK("task", "create", "--repo", "api", "--harness", "pi", "--objective", "Work")
			env.OK("task", "start", "t_1")
			env.StartDaemon()
			waitStateFromDaemon(t, env, "t_1", "running")
			if run := env.OK("task", "log", "t_1")["run"].(map[string]any); run["pi_settled"] != true || run["turn_reported"] != false || run["generation"] != float64(1) {
				t.Fatalf("settlement was not recorded as an unreported exit: %v", run)
			}
			if ownerInput {
				env.OK("task", "send", "t_1", "Please finish")
			} else {
				agePiExit(t, env)
			}
			if task := waitStateFromDaemon(t, env, "t_1", "held"); task["reason"] != "no_report" {
				t.Fatalf("unexpected hold: %v", task)
			}
			if run := env.OK("task", "log", "t_1")["run"].(map[string]any); run["purpose"] != purpose || run["generation"] != float64(2) || run["turn_reported"] != false {
				t.Fatalf("expected one recovery run, with purpose %s: %v", purpose, run)
			}
			if calls := callsFor(env, "t_1", 1); len(calls) != 1 || strings.Contains(calls[0]["brief"].(string), "Please finish") != ownerInput {
				t.Fatalf("unexpected recovery brief: %v", calls)
			}
		})
	}
}

func agePiExit(t *testing.T, env *testkit.Env) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(env.Home, ".local", "state", "shephrd", "shephrd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE runs SET exited_at = '2020-01-01T00:00:00.000000000Z' WHERE generation = 1 AND liveness = 'exited'`); err != nil {
		t.Fatal(err)
	}
}

func TestPiWorkerSettledPreservesTerminalReports(t *testing.T) {
	for report, state := range map[string]string{"question": "waiting", "blocker": "held"} {
		t.Run(report, func(t *testing.T) {
			env := withHerdr(t)
			env.Script(map[string][][]action{"t_1": {{
				{"pi_event": "agent_end"}, {"pi_event": "agent_settled"}, {"report": []string{report, "Need owner input"}},
			}}})
			env.OK("task", "create", "--repo", "api", "--harness", "pi", "--objective", "Work")
			env.OK("task", "start", "t_1")
			env.StartDaemon()
			task := waitStateFromDaemon(t, env, "t_1", state)
			if report == "blocker" && task["reason"] != "blocked" {
				t.Fatalf("unexpected hold: %v", task)
			}
			if run := env.OK("task", "log", "t_1")["run"].(map[string]any); run["generation"] != float64(1) || run["pi_settled"] != true || run["turn_reported"] != true {
				t.Fatalf("settlement displaced the report: %v", run)
			}
		})
	}
}
