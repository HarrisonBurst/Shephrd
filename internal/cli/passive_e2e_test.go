package cli_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPassivePiWorkflow(t *testing.T) {
	testPiWorkflow(t, "passive")
}

func TestQuestionResolutionPiWorkflow(t *testing.T) {
	testPiWorkflow(t, "resolution")
}

func TestPersistentPiWorkflow(t *testing.T) {
	testPiWorkflow(t, "persistent")
}

func TestInterruptedPersistentPiWorkflow(t *testing.T) {
	testPiWorkflow(t, "interrupted")
}

func TestManualPiWatcher(t *testing.T) {
	testPiWorkflow(t, "watcher")
}

func TestManualPiWorkflow(t *testing.T) {
	testPiWorkflow(t, "manual")
}

func TestPiTreeActivity(t *testing.T) {
	testPiWorkflow(t, "tree")
}

func testPiWorkflow(t *testing.T, mode string) {
	manual := mode == "manual" || mode == "watcher"
	pi := os.Getenv("SHEPHRD_TEST_PI")
	if !filepath.IsAbs(pi) {
		t.Skip("set SHEPHRD_TEST_PI")
	}
	env, _ := withHarness(t)
	switch mode {
	case "persistent", "interrupted":
		env.Script(map[string][][]action{
			"t_1": {{{"wait": "go"}, {"report": []string{"result", "QuartzPassed"}}, {"report": []string{"note", "Done"}}}},
			"t_2": {{{"wait": "next"}, {"report": []string{"result", "AmberVerified"}}, {"report": []string{"note", "Done"}}}},
		})
	case "passive", "resolution":
		env.Script(map[string][][]action{
			"t_1": {{{"wait": "go"}, {"report": []string{"result", "QuartzPassed"}}, {"report": []string{"note", "Done"}}}},
			"t_2": {{{"wait": "go"}, {"report": []string{"question", "ApproveAmber?"}}, {"report": []string{"note", "Waiting"}}}},
		})
	case "watcher":
		env.AppendConfig("[main_pi]\nmodel = \"fixture/local\"")
	case "manual":
		env.AppendConfig("[main_pi]\nmodel = \"fixture/local\"")
		env.Script(map[string][][]action{
			"t_1": {{{"report": []string{"progress", "Logs record three timeouts. Trace missing."}}, {"wait": "go"}, {"report": []string{"partial"}}, {"sleep": "60s"}}},
			"t_2": {{{"wait": "questions"}, {"report": []string{"question", "ApproveAmber?"}}, {"sleep": "60s"}}},
			"t_3": {{{"wait": "questions"}, {"report": []string{"question", "WhichRegion?"}}, {"sleep": "60s"}}},
		})
	case "tree":
		env.AppendConfig("[timeouts]\nsettle = \"2m\"")
		env.Script(map[string][][]action{
			"t_1": {{{"shephrd": []string{"task", "create", "--repo", "api", "--objective", "PrivateOne"}},
				{"shephrd": []string{"task", "create", "--repo", "api", "--objective", "PrivateTwo"}},
				{"shephrd": []string{"task", "start", "t_2"}}, {"shephrd": []string{"task", "start", "t_3"}},
				{"wait": "parent"}, {"report": []string{"note", "Waiting on both"}}}},
			"t_2": {{{"wait": "one"}, {"work": "One"}, {"report": []string{"result", "One ready"}}}},
			"t_3": {{{"wait": "two"}, {"work": "Two"}, {"report": []string{"result", "Two ready"}}}},
		})
		env.OK("task", "create", "--role", "driver", "--repo", "api", "--objective", "Delegate")
		env.OK("task", "start", "t_1")
	}
	if mode != "tree" {
		env.StartDaemon()
	}
	viewer := filepath.Join(env.Home, "viewer")
	env.OK("inbox", "viewer", "issue", "local", viewer)
	skill := env.OK("skill", "main")["text"].(string)
	config, err := os.ReadFile(env.ConfigPath())
	if err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string]string{"SKILL.md": skill, "viewer.toml": string(config)} {
		if err := os.WriteFile(filepath.Join(env.Home, path), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", filepath.Join(cwd, "testdata/passive.py"), pi, filepath.Join(cwd, "testdata/passive.ts"), filepath.Join(cwd, "../../plugins/pi/shephrd-inbox.ts"))
	if manual {
		bin := t.TempDir()
		wrapper := fmt.Sprintf(`#!/bin/sh
export PI_OFFLINE=1 PI_CODING_AGENT_DIR="$HOME/agent"
if [ "$1" != "-p" ]; then set -- -e %q --skill "$HOME/SKILL.md" "$@"; fi
exec %q -e %q "$@"
`, cmd.Args[4], pi, cmd.Args[3])
		if err := os.WriteFile(filepath.Join(bin, "pi"), []byte(wrapper), 0700); err != nil {
			t.Fatal(err)
		}
		env.Path = append([]string{bin}, env.Path...)
		cmd.Args[2] = "manual"
	}
	cmd.Dir = env.Home
	cmd.Env = []string{
		"WORKFLOW=" + mode, "HOME=" + env.Home, "USER=" + os.Getenv("USER"),
		"PATH=" + strings.Join(env.Path, ":") + ":" + os.Getenv("PATH"),
		"TERM=xterm-256color", "PI_OFFLINE=1", "PI_CODING_AGENT_DIR=" + env.Home + "/agent",
		"SHEPHRD_CONFIG=" + env.ConfigPath(),
		"SHEPHRD_PI_CONFIG=" + env.Home + "/viewer.toml",
		"SHEPHRD_PI_PASSIVE_FILE=" + viewer, "SHEPHRD_PI_BIN=" + env.Bin,
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, env.DaemonLog())
	} else {
		t.Log(string(out))
	}
	if mode == "tree" {
		for _, id := range []string{"t_1", "t_2", "t_3"} {
			if len(callsFor(env, id, 0)) != 1 || len(commandErrors(env, id)) != 0 {
				t.Fatalf("unexpected calls for %s: %v", id, env.Calls())
			}
		}
	}
}
