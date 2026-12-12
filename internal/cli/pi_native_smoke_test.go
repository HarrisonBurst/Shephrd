package cli_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestPiNativeSettlementOffline(t *testing.T) {
	pi := os.Getenv("SHEPHRD_TEST_PI")
	if pi == "" {
		t.Skip("set SHEPHRD_TEST_PI to an installed Pi executable")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(pi) {
		t.Fatal("SHEPHRD_TEST_PI must be an absolute path")
	}
	env := withHerdr(t)
	write := func(path, text string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(env.Home, "pi-bin")
	write(filepath.Join(bin, "pi"), fmt.Sprintf(`#!/bin/sh
export TERM=xterm-256color PI_CODING_AGENT_DIR="$HOME/offline-pi"
export PI_OFFLINE=1
exec %q "$HOME/pi-bin/tty.py" %q "$@"
`, python, pi), 0o700)
	write(filepath.Join(bin, "tty.py"), `import errno, fcntl, os, struct, subprocess, sys, termios
master, terminal = os.openpty()
fcntl.ioctl(terminal, termios.TIOCSWINSZ, struct.pack("HHHH", 24, 80, 0, 0))
signal_fd = int(os.environ["SHEPHRD_PI_SETTLEMENT_FD"])
p = subprocess.Popen(sys.argv[1:], stdin=terminal, stdout=terminal, stderr=terminal, pass_fds=(signal_fd,))
os.close(terminal)
while True:
    try:
        chunk = os.read(master, 4096)
    except OSError as error:
        if error.errno != errno.EIO:
            raise
        break
    if not chunk:
        break
    os.write(1, chunk)
sys.exit(p.wait())
`, 0o600)
	env.Path = append([]string{bin}, env.Path...)
	write(filepath.Join(env.Home, "offline-pi", "extensions", "offline.ts"), `import { createAssistantMessageEventStream } from "@earendil-works/pi-ai";
import { execFileSync } from "node:child_process";
export default function(pi) {
  const cost = { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 };
  pi.registerProvider("fixture", {
    api: "fixture-offline", baseUrl: "http://127.0.0.1:1", apiKey: "offline",
    models: [{ id: "local", name: "Offline Fixture", reasoning: false, input: ["text"], cost, contextWindow: 32768, maxTokens: 1024 }],
    streamSimple(model) {
      execFileSync("shephrd", ["report", "progress", "Offline Pi made progress"]);
      const stream = createAssistantMessageEventStream();
      const message = { role: "assistant", content: [], api: model.api, provider: model.provider, model: model.id, stopReason: "stop", timestamp: Date.now(), usage: { ...cost, totalTokens: 0, cost: { ...cost, total: 0 } } };
      stream.push({ type: "start", partial: message });
      stream.push({ type: "done", reason: "stop", message });
      stream.end();
      return stream;
    },
  });
}
`, 0o600)
	env.OK("task", "create", "--repo", "api", "--harness", "pi", "--model", "fixture/local", "--objective", "Offline Pi settlement")
	env.OK("task", "start", "t_1")
	env.StartDaemon()
	t.Cleanup(func() {
		if t.Failed() {
			terminal, _ := os.ReadFile(filepath.Join(env.Home, ".fakeherdr", "p1.log"))
			t.Logf("terminal:\n%s\ndaemon:\n%s", terminal, env.DaemonLog())
		}
	})
	waitStateFromDaemon(t, env, "t_1", "running")
	if run := env.OK("task", "log", "t_1")["run"].(map[string]any); run["liveness"] != "exited" || run["pi_settled"] != true || run["turn_reported"] != false || run["exit_status"] != float64(0) {
		t.Fatalf("actual Pi did not exit after native settlement: %v", run)
	}
	events := env.OK("task", "show", "t_1")["events"].([]any)
	if !slices.ContainsFunc(events, func(v any) bool {
		e := v.(map[string]any)
		return e["name"] == "task.progress" && e["data"].(map[string]any)["body"] == "Offline Pi made progress"
	}) {
		t.Fatal("the offline model did not run")
	}
}
