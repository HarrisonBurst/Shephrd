package cli_test

import (
	"database/sql"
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
	firstArgs, secondArgs := toStrings(first["args"]), toStrings(second["args"])
	if i, j := slices.Index(firstArgs, "--session-id"), slices.Index(secondArgs, "--session-id"); i < 0 || j < 0 || firstArgs[i+1] != secondArgs[j+1] {
		t.Fatalf("session not reused: %v, %v", firstArgs, secondArgs)
	}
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
