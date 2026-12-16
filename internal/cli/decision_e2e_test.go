package cli_test

import (
	"fmt"
	"strings"
	"testing"
)

func TestMainChatDecisionGuidance(t *testing.T) {
	env, _ := withDaemon(t)
	skill := env.OK("skill", "main")["text"].(string)
	_, relay, found := strings.Cut(skill, "## Relay chat decisions")
	if !found {
		t.Fatal("missing chat decision handling")
	}
	relay, _, _ = strings.Cut(relay, "\n## ")
	for _, rule := range []string{
		"relay it this turn", "clarification", "ambiguous", "Archive instead", "Never infer approval or a grant",
		"inbox --all", "after read or ACK", "event.data.request", "awaiting_you", "task show <task>",
		"task send <task> - --reply-to <question> --rev <rev>", "task.reply", "Never blindly retry", "without waiting or polling",
	} {
		if !strings.Contains(relay, rule) {
			t.Errorf("missing relay guidance: %q", rule)
		}
	}
}

func TestQuestionEscalation(t *testing.T) {
	env, _ := withDaemon(t)
	env.OK("task", "create", "--role", "driver", "--repo", "api", "--objective", "Check release")
	env.Script(map[string][][]action{"t_1": {{{"report": []string{"question", "Approve release?"}}, {"report": []string{"question", "Which version?"}}, {"report": []string{"note", "Waiting"}}}}})
	env.OK("task", "start", "t_1")
	env.WaitState("t_1", "waiting")
	env.OK("inbox", "ack", "1")
	if item := env.OK("inbox", "--all")["items"].([]any)[0].(map[string]any); item["decision"] != "waiting_main" || item["question"] == nil || item["rev"] == nil {
		t.Fatalf("owner recovery: %v", item)
	}
	env.OK("inbox", "viewer", "issue", "local", env.Home+"/viewer")
	decision := func(summary, state string) (string, string) {
		t.Helper()
		env.Vars["SHEPHRD_VIEWER_FILE"] = env.Home + "/viewer"
		defer delete(env.Vars, "SHEPHRD_VIEWER_FILE")
		for _, v := range env.OK("inbox", "view")["items"].([]any) {
			i := v.(map[string]any)
			if i["summary"] == summary && i["decision"] == state && i["open"] == (state != "answered") {
				return fmt.Sprint(i["question"]), i["rev"].(string)
			}
		}
		t.Fatalf("missing %s %s", summary, state)
		return "", ""
	}
	const first = "Approve release?"
	q, initial := decision(first, "waiting_main")
	env.OK("task", "escalate", "t_1", q, "--rev", initial)
	_, rev := decision(first, "awaiting_you")
	other, r := decision("Which version?", "waiting_main")
	env.OK("task", "escalate", "t_1", other, "--rev", r)
	env.Refused("invalid_state", "task", "escalate", "t_1", q, "--rev", rev)
	env.Refused("usage", "task", "withdraw", "t_1", q, " ", "--rev", rev)
	env.Refused("stale_revision", "task", "send", "t_1", "Yes", "--reply-to", q)
	env.OK("task", "withdraw", "t_1", q, "No longer releasing", "--rev", rev)
	_, next := decision(first, "waiting_main")
	env.Refused("stale_revision", "task", "escalate", "t_1", q, "--rev", initial)
	env.Refused("stale_revision", "task", "send", "t_1", "Yes", "--reply-to", q)
	env.OK("task", "escalate", "t_1", q, "--rev", next)
	env.Refused("stale_revision", "task", "withdraw", "t_1", q, "again", "--rev", rev)
	env.Refused("stale_revision", "task", "send", "t_1", "Yes", "--reply-to", q, "--rev", rev)
	target := env.OK("inbox", "--all")["items"].([]any)[0].(map[string]any)
	if target["task"] != "t_1" || fmt.Sprint(target["question"]) != q || target["decision"] != "awaiting_you" {
		t.Fatalf("wrong target: %v", target)
	}
	request := target["event"].(map[string]any)["data"].(map[string]any)["request"]
	current := target["rev"].(string)
	awaiting := func(want int) {
		t.Helper()
		env.Vars["SHEPHRD_VIEWER_FILE"] = env.Home + "/viewer"
		defer delete(env.Vars, "SHEPHRD_VIEWER_FILE")
		got := 0
		for _, item := range env.OK("inbox", "view")["items"].([]any) {
			if item.(map[string]any)["decision"] == "awaiting_you" {
				got++
			}
		}
		if got != want {
			t.Fatalf("Awaiting you: got %d, want %d", got, want)
		}
	}
	awaiting(2)
	const answer = "Do not release. Archive instead."
	env.OK("task", "send", "t_1", answer, "--reply-to", q, "--rev", current)
	env.Refused("invalid_reply", "task", "send", "t_1", answer, "--reply-to", q, "--rev", current)
	awaiting(1)
	shown := env.OK("task", "show", "t_1")
	if requests := shown["requests"].([]any); len(requests) != 1 || requests[0].(map[string]any)["seq"] != request {
		t.Fatalf("unexpected requests: %v", requests)
	}
	replies := 0
	for _, v := range shown["events"].([]any) {
		event := v.(map[string]any)
		if event["name"] != "task.reply" {
			continue
		}
		replies++
		data := event["data"].(map[string]any)
		if data["request"] != request || fmt.Sprint(data["reply_to"]) != q || data["body"] != answer {
			t.Fatalf("wrong reply: %v", event)
		}
	}
	if replies != 1 {
		t.Fatalf("got %d replies", replies)
	}
	decision(first, "answered")
	decision("Which version?", "awaiting_you")
	env.Refused("invalid_reply", "task", "escalate", "t_1", q, "--rev", current)
}
