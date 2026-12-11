package cli_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shephrd/internal/testkit"
)

type rexState struct {
	Sessions []struct {
		ID    string `json:"session_id"`
		Label string `json:"label"`
	} `json:"sessions"`
	Blocks []map[string]any `json:"blocks"`
}

func installRex(t *testing.T, home string) (bin, plugin string) {
	fake, _ := os.ReadFile(testkit.Tool(t, "./internal/testkit/fakerex", "fakerex"))
	bin = filepath.Join(home, "rexbin")
	os.MkdirAll(bin, 0o755)
	os.WriteFile(filepath.Join(bin, "rex"), fake, 0o755)
	return bin, testkit.Tool(t, "./plugins/rex", "shephrd-rex")
}

func rexBlocks(t *testing.T, home string) rexState {
	cmd := exec.Command(filepath.Join(home, "rexbin", "rex"), "ls", "--json")
	cmd.Env = append(os.Environ(), "HOME="+home)
	cmd.Run()
	body, _ := os.ReadFile(filepath.Join(home, ".fakerex", "state.json"))
	var st rexState
	json.Unmarshal(body, &st)
	return st
}

func TestSessionsRunInARexTab(t *testing.T) {
	env, _ := withHarness(t)
	bin, exe := installRex(t, env.Home)
	env.Path = append([]string{bin}, env.Path...)
	pkg, _ := filepath.EvalSymlinks(t.TempDir())
	plugin := filepath.Join(pkg, "plugins", "rex")
	os.MkdirAll(filepath.Join(plugin, "bin"), 0o755)
	body, _ := os.ReadFile(exe)
	os.WriteFile(filepath.Join(plugin, "bin", "shephrd-rex"), body, 0o755)
	manifest, _ := os.ReadFile(filepath.Join("..", "..", "plugins", "rex", "plugin.toml"))
	os.WriteFile(filepath.Join(plugin, "plugin.toml"), manifest, 0o644)
	config, _ := os.ReadFile(env.ConfigPath())
	os.WriteFile(env.ConfigPath(), append([]byte("presentation = \"rex\"\n"), config...), 0o600)
	env.AppendConfig(`[packages.firstparty]
path = "` + pkg + `"

[plugins.rex]
package = "firstparty"

[plugins.rex.options]
session = "Shephrd tests"

[repos.api.landing]
mode = "direct"
method = "fast-forward"`)

	env.OK("task", "create", "--repo", "api", "--objective", "Fix it")
	run := env.OK("task", "start", "t_1")["run"].(map[string]any)
	env.StartDaemon()
	if run["endpoint"] == nil || run["liveness"] != "starting" {
		t.Fatalf("presented run: %v", run)
	}
	env.WaitState("t_1", "done")
	call := callsFor(env, "t_1", 0)[0]
	if call["interactive"] != true {
		t.Fatalf("the harness did not run its own UI: %v", call["args"])
	}
	st := rexBlocks(t, env.Home)
	if len(st.Sessions) != 1 || st.Sessions[0].Label != "Shephrd tests" || len(st.Blocks) != 1 {
		t.Fatalf("rex state: %+v", st)
	}
	tab := st.Blocks[0]
	if tab["label"] != "Fix it" || tab["session_id"] != st.Sessions[0].ID || tab["cwd"] == "" || tab["runs"] != float64(1) ||
		!strings.Contains(tab["command"].(string), "_run") || strings.Contains(tab["command"].(string), envOf(call)["SHEPHRD_RUN_TOKEN"]) {
		t.Fatalf("tab: %v", tab)
	}
	var at map[string]string
	if err := json.Unmarshal([]byte(run["endpoint"].(string)), &at); err != nil || at["block_id"] != tab["block_id"] || at["host_id"] != "h1" || at["server"] != "unix:///fake/rex.sock" {
		t.Fatalf("endpoint: %v", run["endpoint"])
	}
	env.Eventually("the reported turn to close its own tab", func() bool {
		return rexBlocks(t, env.Home).Blocks[0]["closed"] == true
	})
}

func TestRexProbeTrustsAbsenceOnlyFromItsOwnServer(t *testing.T) {
	home := t.TempDir()
	bin, exe := installRex(t, home)
	call := func(body map[string]string) map[string]string {
		t.Helper()
		req, _ := json.Marshal(map[string]any{"protocol": 1, "kind": "provide", "plugin": map[string]any{"name": "rex", "options": map[string]any{}}, "body": body})
		cmd := exec.Command(exe)
		cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
		cmd.Stdin = strings.NewReader(string(req))
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v", body, err)
		}
		var resp map[string]string
		json.Unmarshal(out, &resp)
		return resp
	}
	probe := func(endpoint string) string {
		return call(map[string]string{"operation": "probe", "endpoint": endpoint})["state"]
	}

	endpoint := call(map[string]string{"operation": "open", "title": "Probe", "workspace": home})["endpoint"]
	if st := rexBlocks(t, home); len(st.Sessions) != 1 || st.Sessions[0].Label != "Shephrd tasks" {
		t.Fatalf("default session: %+v", st)
	}
	if state := probe(endpoint); state != "present" {
		t.Fatalf("open tab probed %s", state)
	}
	call(map[string]string{"operation": "focus", "endpoint": endpoint})
	if rexBlocks(t, home).Blocks[0]["focused"] != true {
		t.Fatal("focus did not reach the block")
	}
	call(map[string]string{"operation": "run", "endpoint": endpoint, "command": "exit 0"})
	for deadline := time.Now().Add(10 * time.Second); rexBlocks(t, home).Blocks[0]["closed"] != true; time.Sleep(25 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the tab did not close after its command exited")
		}
	}
	if state := probe(endpoint); state != "absent" {
		t.Fatalf("closed tab probed %s", state)
	}

	os.WriteFile(filepath.Join(home, ".fakerex", "host_id"), []byte("h2"), 0o600)
	if state := probe(endpoint); state != "uncertain" {
		t.Fatalf("closed tab on another server probed %s", state)
	}
	os.Remove(filepath.Join(home, ".fakerex", "host_id"))
	os.WriteFile(filepath.Join(home, ".fakerex", "down"), nil, 0o600)
	if state := probe(endpoint); state != "uncertain" {
		t.Fatalf("unreachable server probed %s", state)
	}
	os.Remove(filepath.Join(home, ".fakerex", "down"))
	var at map[string]string
	json.Unmarshal([]byte(endpoint), &at)
	at["server"] = "unix:///elsewhere.sock"
	moved, _ := json.Marshal(at)
	if state := probe(string(moved)); state != "uncertain" {
		t.Fatalf("tab on an unreachable server address probed %s", state)
	}
	for _, partial := range []string{"", `{"block_id":"block:1"}`} {
		if state := probe(partial); state != "uncertain" {
			t.Fatalf("partial endpoint %q probed %s", partial, state)
		}
	}
}
