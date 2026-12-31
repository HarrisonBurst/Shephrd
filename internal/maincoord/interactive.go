package maincoord

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"shephrd/internal/config"
	"shephrd/internal/coordination"
	"shephrd/internal/fault"
	"shephrd/internal/proc"
	"shephrd/internal/store"
	"strings"
)

//go:embed interactive.ts
var observer []byte

func Interactive(ctx context.Context, db *store.Store, cfg *config.Config, getenv config.Getenv, in io.Reader, out io.Writer, manual bool, gate sendGate) (any, error) {
	denied := fault.New("interactive_unavailable", "requires a local terminal and idle registered Pi main")
	if in != os.Stdin || out != os.Stdout || syscall.Getpgrp() != os.Getpid() || cfg.Home != "" || cfg.Driver != "main" || !manual && (cfg.MainPi.Model == "" || len(cfg.Plugins) != 0) {
		return nil, denied
	}
	for _, fd := range []int{0, 1} {
		if _, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ); err != nil {
			return nil, denied
		}
	}
	id, err := proc.Of(os.Getpid())
	if err != nil {
		return nil, err
	}
	if manual {
		return manualInteractive(ctx, db, cfg, getenv, id, gate)
	}
	var s State
	err = db.Write(ctx, func(tx *store.Tx) error {
		current, err := Load(tx)
		if err != nil {
			return err
		}
		if current.State != "idle" || current.PiModel != cfg.MainPi.Model {
			return denied
		}
		res, err := tx.Exec(`UPDATE main_coordinator SET interactive_snapshot='active',state='running',kind='interactive',ready=0,turn=turn+1,pid=?,started=?,item=0 WHERE id=1 AND (ready=1 OR interactive_snapshot!='' OR NOT EXISTS(SELECT 1 FROM surface_inputs)) AND NOT EXISTS(SELECT 1 FROM surface_inputs WHERE answered=0) AND NOT EXISTS(SELECT 1 FROM pin_reviews WHERE claimed=0)`, id.PID, id.Start)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return denied
		}
		s, err = Load(tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	dir := TurnDir(cfg, s.Turn)
	err = os.Mkdir(dir, 0700)
	if err == nil {
		err = runInteractive(ctx, db, cfg, getenv, s, dir)
		if cleanup := os.RemoveAll(dir); cleanup != nil {
			return nil, cleanup
		}
	}
	_, release := db.Exec(`UPDATE main_coordinator SET state='idle',kind='',ready=0,pid=0,started='',item=0 WHERE session=? AND turn=? AND state='running' AND kind='interactive'`, s.Session, s.Turn)
	if err != nil {
		return nil, err
	}
	return map[string]any{"turn": s.Turn}, release
}

func runInteractive(ctx context.Context, db *store.Store, cfg *config.Config, getenv config.Getenv, s State, dir string) error {
	sessions := filepath.Join(Dir(cfg), "tui")
	if s.manual {
		sessions = filepath.Join(Dir(cfg), "manual", "tui")
	}
	if err := os.MkdirAll(sessions, 0700); err != nil {
		return err
	}
	path := filepath.Join(sessions, "foreground.jsonl")
	ext := filepath.Join(dir, "observer.ts")
	if err := os.WriteFile(ext, observer, 0600); err != nil {
		return err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	self, err := os.Executable()
	if err != nil {
		w.Close()
		return err
	}
	args := []string{"--session-dir", sessions, "--session", path, "-e", ext}
	if s.PiModel != "" {
		args = append(args, "--model", s.PiModel)
	}
	cmd := exec.CommandContext(ctx, "pi", args...)
	if s.manual {
		cmd.Env = append(cmd.Env, "SHEPHRD_REVIEW_DIR="+dir)
	}
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "SHEPHRD_MAIN_TOKEN=") && !strings.HasPrefix(entry, "SHEPHRD_REVIEW_DIR=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	if s.manual && filepath.IsAbs(getenv("SHEPHRD_PI_PASSIVE_FILE")) && filepath.IsAbs(getenv("SHEPHRD_PI_BIN")) {
		cmd.Env = append(cmd.Env, "SHEPHRD_PI_BIN="+self)
	}
	cmd.Env = append(cmd.Env, "PATH="+filepath.Dir(self)+":"+getenv("PATH"), "SHEPHRD_CONFIG="+cfg.Path, "SHEPHRD_MAIN_SESSION="+path)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.ExtraFiles = []*os.File{w}
	err = cmd.Start()
	w.Close()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer r.Close()
		child, err := proc.Of(cmd.Process.Pid)
		if err != nil {
			return
		}
		if s.manual {
			finished := make(chan struct{})
			go func() { defer close(finished); reviewQuestions(ctx, db, cfg, s, child, dir) }()
			defer func() { cancel(); <-finished }()
		}
		observe(ctx, db, cfg, getenv, s, child, dir, path, r)
	}()
	err = cmd.Wait()
	cancel()
	r.Close()
	<-done
	return err
}

func observe(parent context.Context, db *store.Store, cfg *config.Config, getenv config.Getenv, s State, child proc.Identity, dir, path string, r io.Reader) {
	events := bufio.NewScanner(r)
	var submission struct {
		Input     string
		Size      int64
		Submitted int64
	}
	var settled chan struct{}
	var stop func()
	reset := func() {
		if stop != nil {
			stop()
			stop = nil
		}
		settled = nil
		submission.Input = ""
	}
	defer reset()
	for events.Scan() {
		event := events.Text()
		if event == "settled" && settled != nil {
			close(settled)
			settled = nil
			continue
		}
		input, size, submitted := submission.Input, submission.Size, submission.Submitted
		reset()
		if event != "running "+s.PiModel || input == "" {
			if json.Unmarshal(events.Bytes(), &submission) != nil {
				submission.Input = ""
			}
			continue
		}
		ctx, cancel := context.WithCancel(parent)
		done := make(chan struct{})
		settled = make(chan struct{})
		go func(idle <-chan struct{}) {
			defer close(done)
			observeSubmission(ctx, db, cfg, getenv, s, child, dir, path, input, size, submitted, idle)
		}(settled)
		stop = func() { cancel(); <-done }
	}
}

func observeSubmission(ctx context.Context, db *store.Store, cfg *config.Config, getenv config.Getenv, s State, child proc.Identity, dir, path, input string, size, submitted int64, settled <-chan struct{}) {
	data, err := os.ReadFile(path)
	if (err != nil && !os.IsNotExist(err)) || size < 0 || size > int64(len(data)) {
		return
	}
	before := data[:size]
	if os.WriteFile(filepath.Join(dir, "before.jsonl"), before, 0600) != nil {
		return
	}
	s.Snapshot = fingerprint(before)
	if _, err = db.ExecContext(ctx, `UPDATE `+s.interactiveTable()+` SET ready=1,interactive_snapshot=? WHERE session=? AND turn=? AND state='running' AND kind='interactive' AND NOT EXISTS(SELECT 1 FROM surface_inputs WHERE answered=0) AND (NOT ? OR NOT EXISTS(SELECT 1 FROM surface_replies WHERE time>=?))`, s.Snapshot, s.Session, s.Turn, s.manual, store.Timestamp(time.UnixMilli(submitted))); err != nil {
		return
	}
	defer db.Exec(`UPDATE `+s.interactiveTable()+` SET ready=0,item=0 WHERE session=? AND turn=? AND kind='interactive'`, s.Session, s.Turn)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if db.QueryRowContext(ctx, `SELECT item FROM `+s.interactiveTable()+` WHERE session=? AND turn=? AND state='running' AND kind='interactive' AND ready=1`, s.Session, s.Turn).Scan(&s.Item) != nil {
			return
		}
		if s.Item == 0 {
			continue
		}
		reviewInteractive(ctx, db, cfg, getenv, s, child, dir, path, before, input, settled)
		if _, err := db.ExecContext(ctx, `UPDATE `+s.interactiveTable()+` SET item=0 WHERE session=? AND turn=? AND kind='interactive' AND item=?`, s.Session, s.Turn, s.Item); err != nil {
			return
		}
	}
}
func reviewInteractive(ctx context.Context, db *store.Store, cfg *config.Config, getenv config.Getenv, s State, child proc.Identity, dir, path string, before []byte, input string, settled <-chan struct{}) {
	submitted := input
	select {
	case <-settled:
		result, err := foregroundResult(s, path, before, input)
		if err != nil {
			return
		}
		submitted += "\nFinal foreground response: " + result
	default:
	}
	advice := reviewPin(ctx, db, cfg, getenv, s, dir, submitted)
	if advice == nil {
		return
	}
	marker := filepath.Join(dir, "proposal.ready")
	if os.WriteFile(marker, nil, 0600) != nil {
		return
	}
	defer os.Remove(marker)
	select {
	case <-ctx.Done():
		return
	case <-settled:
	}
	db.Write(ctx, func(tx *store.Tx) error {
		if err := decidePin(tx, cfg, s, advice[0], advice[1]); err != nil {
			return err
		}
		if _, err := foregroundResult(s, path, before, input); err != nil || child.Probe() != "live" {
			return coordination.ErrPending
		}
		return ctx.Err()
	})
}

func foregroundResult(s State, path string, before []byte, input string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil || !bytes.HasPrefix(data, before) {
		return "", coordination.ErrPending
	}

	lines := bytes.Split(bytes.TrimSpace(data[len(before):]), []byte("\n"))
	seen := false
	var result string
	for _, line := range lines {
		var entry struct {
			Type    string
			Message struct {
				Role, StopReason, Model, Provider string
				Content                           json.RawMessage
			}
		}
		if json.Unmarshal(line, &entry) != nil || entry.Type == "compaction" {
			return "", coordination.ErrPending
		}
		if entry.Type != "message" {
			continue
		}
		m := entry.Message
		switch m.Role {
		case "user":
			var parts []struct{ Type, Text string }
			if seen || json.Unmarshal(m.Content, &parts) != nil || len(parts) != 1 || parts[0].Type != "text" || parts[0].Text != input {
				return "", coordination.ErrPending
			}
			seen = true
		case "assistant":
			if !seen || result != "" || m.Provider+"/"+m.Model != s.PiModel {
				return "", coordination.ErrPending
			}
			if m.StopReason == "toolUse" {
				continue
			}
			var err error
			result, _, err = completedPi(s, nil, line)
			if err != nil {
				return "", err
			}
		case "toolResult":
			if !seen || result != "" {
				return "", coordination.ErrPending
			}
		default:
			return "", coordination.ErrPending
		}
	}
	if result == "" {
		return "", coordination.ErrPending
	}
	return result, nil
}
