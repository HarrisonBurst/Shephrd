// Command shephrd-rex is a Shephrd presentation provider: it runs each
// task's turns in separate tabs of a Rex session.
// Shephrd still owns the process; Rex only shows it.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

type request struct {
	Kind   string `json:"kind"`
	Plugin struct {
		Options map[string]any `json:"options"`
	} `json:"plugin"`
	Body struct {
		Operation string `json:"operation"`
		Title     string `json:"title"`
		Command   string `json:"command"`
		Workspace string `json:"workspace"`
		Endpoint  string `json:"endpoint"`
	} `json:"body"`
}

// endpoint pins a block to the server that created it. A block keeps its
// ID when its tab moves between sessions, so the block ID also names its
// session in every call.
type endpoint struct {
	Server string `json:"server"`
	Host   string `json:"host_id"`
	Block  string `json:"block_id"`
}

type server struct {
	Endpoint string `json:"endpoint"`
	Host     string `json:"host_id"`
}

var session string

func main() {
	var req request
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		fmt.Fprintln(os.Stderr, "decode request:", err)
		os.Exit(2)
	}
	if req.Kind != "provide" {
		json.NewEncoder(os.Stdout).Encode(map[string]any{})
		return
	}
	session, _ = req.Plugin.Options["session"].(string)
	if session == "" {
		session = "Shephrd tasks"
	}
	out, err := handle(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	json.NewEncoder(os.Stdout).Encode(out)
}

// rex runs one Rex command against addr, or the default local server when
// addr is empty. It never starts a server, so a missing one is an error
// rather than a new, empty server.
func rex(addr string, args ...string) ([]byte, error) {
	global := []string{"--autostart=false"}
	if addr != "" {
		global = append(global, "--server", addr)
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("rex", append(global, args...)...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, &rexError{args[0], err, strings.TrimSpace(stderr.String())}
	}
	return stdout.Bytes(), nil
}

type rexError struct {
	command string
	err     error
	stderr  string
}

func (e *rexError) Error() string { return fmt.Sprintf("rex %s: %v: %s", e.command, e.err, e.stderr) }

func (e *rexError) notFound() bool {
	var exit *exec.ExitError
	return errors.As(e.err, &exit) && exit.ExitCode() == 3 && strings.Contains(e.stderr, "not found")
}

func whoami(addr string) (server, error) {
	var s server
	out, err := rex(addr, "whoami", "--json")
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(out, &s); err != nil || s.Endpoint == "" || s.Host == "" {
		return s, fmt.Errorf("rex whoami returned no server identity: %s", out)
	}
	return s, nil
}

// sessionID finds the configured session by ID or label, creating a
// session with that label when there is none.
func sessionID(addr string) (string, error) {
	out, err := rex(addr, "ls", "--json")
	if err != nil {
		return "", err
	}
	var listed struct {
		Sessions []struct {
			ID    string `json:"session_id"`
			Label string `json:"label"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(out, &listed); err != nil {
		return "", fmt.Errorf("rex ls: %v", err)
	}
	for _, s := range listed.Sessions {
		if s.ID == session || s.Label == session {
			return s.ID, nil
		}
	}
	out, err = rex(addr, "new", session, "--json")
	if err != nil {
		return "", err
	}
	var created struct {
		ID string `json:"session_id"`
	}
	if err := json.Unmarshal(out, &created); err != nil || created.ID == "" {
		return "", fmt.Errorf("rex new returned no session: %s", out)
	}
	return created.ID, nil
}

func handle(req request) (map[string]string, error) {
	var at endpoint
	if req.Body.Endpoint != "" {
		if err := json.Unmarshal([]byte(req.Body.Endpoint), &at); err != nil {
			return nil, fmt.Errorf("endpoint: %v", err)
		}
	}
	switch req.Body.Operation {
	case "open":
		s, err := whoami("")
		if err != nil {
			return nil, err
		}
		id, err := sessionID(s.Endpoint)
		if err != nil {
			return nil, err
		}
		out, err := rex(s.Endpoint, "window", "new", "-s", id, req.Body.Title, "-c", req.Body.Workspace, "--focus=false", "--json")
		if err != nil {
			return nil, err
		}
		var created struct {
			Blocks []string `json:"block_ids"`
		}
		if err := json.Unmarshal(out, &created); err != nil || len(created.Blocks) != 1 || created.Blocks[0] == "" {
			return nil, fmt.Errorf("rex window new returned no block: %s", out)
		}
		encoded, _ := json.Marshal(endpoint{Server: s.Endpoint, Host: s.Host, Block: created.Blocks[0]})
		return map[string]string{"endpoint": string(encoded)}, nil
	case "run":
		_, err := rex(at.Server, "send", "-s", at.Block, "-b", at.Block, "--", req.Body.Command)
		if err == nil {
			_, err = rex(at.Server, "send-key", "-s", at.Block, "-b", at.Block, "enter")
		}
		return map[string]string{}, err
	case "probe":
		return map[string]string{"state": blockState(at)}, nil
	case "focus":
		_, err := rex(at.Server, "focus", "-s", at.Block, at.Block)
		return map[string]string{}, err
	}
	return nil, fmt.Errorf("unknown presentation operation %q", req.Body.Operation)
}

// blockState trusts a missing block only from the server that created it.
func blockState(at endpoint) string {
	if at.Server == "" || at.Host == "" || at.Block == "" {
		return "uncertain"
	}
	if s, err := whoami(at.Server); err != nil || s.Host != at.Host {
		return "uncertain"
	}
	out, err := rex(at.Server, "block", "inspect", "-s", at.Block, at.Block, "--json")
	var failed *rexError
	switch {
	case err == nil:
		var found struct {
			Block struct {
				ID string `json:"block_id"`
			} `json:"block"`
		}
		if json.Unmarshal(out, &found) == nil && found.Block.ID == at.Block {
			return "present"
		}
	case errors.As(err, &failed) && failed.notFound():
		return "absent"
	}
	return "uncertain"
}
