package cli_test

import (
	"fmt"
	"testing"
)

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
	_, current := decision(first, "awaiting_you")
	env.OK("task", "send", "t_1", "Do not release", "--reply-to", q, "--rev", current)
	decision(first, "answered")
	decision("Which version?", "awaiting_you")
	env.Refused("invalid_reply", "task", "escalate", "t_1", q, "--rev", current)
}
