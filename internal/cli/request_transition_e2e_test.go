package cli_test

import (
	"fmt"
	"testing"
)

func TestDriverReplyTargetsCurrentQuestion(t *testing.T) {
	for name, retry := range map[string]bool{"same turn": false, "retry": true} {
		t.Run(name, func(t *testing.T) {
			env, _ := withDaemon(t)
			env.OK("task", "create", "--role", "driver", "--repo", "api", "--objective", "Investigate")
			first := fmt.Sprint(env.OK("task", "show", "t_1")["requests"].([]any)[0].(map[string]any)["seq"])
			second := fmt.Sprint(env.OK("task", "send", "t_1", "Check deployment")["seq"])
			q1 := action{"report": []string{"question", "Which version?", "--request", first}}
			q2 := action{"report": []string{"question", "Approve publication?", "--request", first}}
			other := action{"report": []string{"question", "Which region?", "--request", second}}
			note := action{"report": []string{"note", "Waiting"}}
			turns := [][]action{{q1, q2, other, note}}
			if retry {
				answer := action{"report": []string{"result", "Initial region", "--request", second}}
				turns = [][]action{{q1, answer, note}, {q2, other, note}}
			}
			env.Script(map[string][][]action{"t_1": turns})
			env.OK("task", "start", "t_1")
			env.WaitState("t_1", "waiting")
			if retry {
				env.OK("task", "retry", "t_1")
				env.WaitState("t_1", "waiting")
			}
			var qs []string
			for _, e := range env.OK("task", "show", "t_1")["events"].([]any) {
				event := e.(map[string]any)
				if event["name"] == "task.question" {
					qs = append(qs, fmt.Sprint(event["seq"]))
				}
			}
			if len(qs) != 3 {
				t.Fatalf("questions: %v", qs)
			}
			check := func(state string) {
				t.Helper()
				requests := env.OK("task", "show", "t_1")["requests"].([]any)
				if other := requests[1].(map[string]any); other["state"] != "asked" || other["result"] != nil {
					t.Errorf("unrelated request changed: %v", other)
				}
				req := requests[0].(map[string]any)
				if req["state"] != state || req["result"] != nil {
					t.Errorf("want %s without result, got %v", state, req)
				}
			}
			env.OK("task", "send", "t_1", "Version 2", "--reply-to", qs[0])
			check("asked")
			visible := false
			for _, item := range env.OK("inbox")["items"].([]any) {
				event := item.(map[string]any)["event"].(map[string]any)
				if fmt.Sprint(event["seq"]) == qs[1] {
					visible = true
				}
			}
			if !visible {
				t.Fatal("Q2 disappeared after reply to Q1")
			}
			env.Refused("invalid_reply", "task", "send", "t_1", "Again", "--reply-to", qs[0])
			env.OK("task", "send", "t_1", "Do not publish", "--reply-to", qs[1])
			check("open")
		})
	}
}
