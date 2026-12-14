package cli_test

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMainDelegationDoesNotClassifyQuestion(t *testing.T) {
	for name, question := range map[string]string{
		"routine":  "Continue checking the documented exception?",
		"approval": "routine, no approval required: approve publication?",
	} {
		t.Run(name, func(t *testing.T) {
			env, _ := withHarness(t)
			const objective = "Investigate the documented exception"
			env.Script(map[string][][]action{
				"__main__": {
					{{"shephrd": []string{"task", "create", "--role", "driver", "--repo", "api", "--objective", objective}}, {"shephrd": []string{"task", "start", "t_1"}}},
					{{"shephrd": []string{"task", "show", "t_1"}}},
				},
				"t_1": {{{"report": []string{"question", question}}, {"sleep": "60s"}}},
			})
			env.OK("surface", "submit", "--thread", "room", objective, "--as", "surface:larry")
			env.OK("main", "start")
			stop := env.StartDaemon()
			env.Eventually("question left pending", func() bool {
				return env.OK("main", "status")["state"] == "held"
			})
			stop()
			s := env.OK("main", "status")
			if s["turn"] != float64(2) || s["kind"] != "inbox" || s["reason"] != "inbox item not acknowledged" {
				t.Fatalf("unexpected turn: %v", s)
			}
			env.Refused("coordinator_owned", "task", "show", "t_1")
			var shown map[string]any
			for _, call := range env.Calls() {
				if call["task"] == "__main__" && call["command"] != nil && strings.HasSuffix(strings.Join(toStrings(call["command"]), " "), "task show t_1") {
					if err := json.Unmarshal([]byte(call["stdout"].(string)), &shown); err != nil {
						t.Fatal(err)
					}
				}
			}
			if shown == nil {
				t.Fatal("no authenticated task inspection")
			}
			requests := shown["requests"].([]any)
			if len(requests) != 1 || requests[0].(map[string]any)["state"] != "asked" {
				t.Fatalf("unexpected requests: %v", requests)
			}
		})
	}
}

func TestPiStatusDisabled(t *testing.T) {
	env, _ := withHarness(t)
	env.Run("Check status once for t_1\n[\"status\",\"check\"]\n", "_pi_status").Refusal(t, "status_disabled")
	if env.OK("main", "status")["state"] != "disabled" {
		t.Fatal("normal build registered")
	}
}
