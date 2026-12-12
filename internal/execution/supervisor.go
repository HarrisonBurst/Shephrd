package execution

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"shephrd/internal/coord"
	"shephrd/internal/proc"
)

// RunSpec is what the launcher hands the supervisor in the run directory.
// The run token travels only in the supervisor's environment.
type RunSpec struct {
	RunID          int64             `json:"run_id,omitempty"`
	LaunchProtocol int               `json:"launch_protocol,omitempty"`
	Command        []string          `json:"command"`
	Env            map[string]string `json:"env,omitempty"`
	Workspace      string            `json:"workspace"`
	Harness        string            `json:"harness"`
	Session        string            `json:"session,omitempty"`
	Shephrd        string            `json:"shephrd"`
	Config         string            `json:"config"`
	Path           string            `json:"path"`
	Home           string            `json:"home"`
	Account        []string          `json:"account,omitempty"`
	// Interactive runs the harness's own UI on the supervisor's terminal.
	Interactive         bool   `json:"interactive,omitempty"`
	ObservePiSettlement bool   `json:"pi_worker,omitempty"` // Keep the original wire key for existing run specs.
	Label               string `json:"label,omitempty"`
}

// TurnGrace is how long an interactive harness may keep writing after its
// turn is reported, before the supervisor ends it.
var TurnGrace = 5 * time.Second

type ExitRecord struct {
	Status              int    `json:"status"`
	Session             string `json:"session,omitempty"`
	Time                string `json:"time"`
	RunID               int64  `json:"run_id,omitempty"`
	SupervisorPID       int    `json:"supervisor_pid,omitempty"`
	SupervisorStartTime string `json:"supervisor_start_time,omitempty"`
	PiSettled           bool   `json:"pi_settled,omitempty"`
}

func LogPath(runDir string) string   { return filepath.Join(runDir, "session.log") }
func ExitPath(runDir string) string  { return filepath.Join(runDir, "exit.json") }
func BriefPath(runDir string) string { return filepath.Join(runDir, "brief.md") }

func spawnSupervisor(runDir, supervisor string, spec RunSpec) error {
	devnull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer devnull.Close()
	supervisorLog, err := os.OpenFile(filepath.Join(runDir, "supervisor.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer supervisorLog.Close()
	cmd := exec.Command(supervisor, "_run", runDir)
	cmd.Env = spec.environment("")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = devnull, supervisorLog, supervisorLog
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

func (s RunSpec) environment(token string) []string {
	return append([]string{"PATH=" + filepath.Dir(s.Shephrd) + ":" + s.Path, "HOME=" + s.Home, "SHEPHRD_CONFIG=" + s.Config, "SHEPHRD_RUN_TOKEN=" + token}, s.Account...)
}

// Supervise is the body of `shephrd _run`: it records its own identity,
// runs the harness to exit, and reports the exit. The harness gets only the
// environment the spec names, never the supervisor's other variables.
func Supervise(runDir string) int {
	body, err := os.ReadFile(filepath.Join(runDir, "run.json"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "read run.json:", err)
		return 1
	}
	var spec RunSpec
	if err := json.Unmarshal(body, &spec); err != nil {
		fmt.Fprintln(os.Stderr, "decode run.json:", err)
		return 1
	}
	legacy := spec.LaunchProtocol == 0 && spec.RunID == 0
	record := ExitRecord{}
	canWriteExit := legacy
	fail := func(message string) int {
		fmt.Fprintln(os.Stderr, message)
		if canWriteExit {
			record.Status, record.Time = 1, time.Now().UTC().Format(time.RFC3339Nano)
			if err := writeRunJSON(ExitPath(runDir), record); err != nil {
				fmt.Fprintln(os.Stderr, "write exit record:", err)
			}
		}
		return 1
	}
	if !legacy && (spec.LaunchProtocol != coord.LaunchProtocol || spec.RunID < 1) {
		return fail("invalid launch protocol or run ID")
	}
	syscall.Setpgid(0, 0)
	if legacy && spec.Interactive {
		foreground()
	}
	token := os.Getenv("SHEPHRD_RUN_TOKEN")
	if token == "" || !legacy {
		if token, err = readToken(runDir); err != nil {
			return fail(err.Error())
		}
	}
	self, err := proc.Of(os.Getpid())
	if err != nil {
		return fail("identify supervisor: " + err.Error())
	}
	identity := []string{"--pid", strconv.Itoa(self.PID), "--start", self.Start}
	if legacy {
		if err := spec.shephrd(token, append([]string{"_started"}, identity...)...); err != nil {
			return fail("record start: " + err.Error())
		}
	} else {
		if err := spec.admit(token, identity); err != nil {
			return fail("record admission: " + err.Error())
		}
		record.RunID, record.SupervisorPID, record.SupervisorStartTime = spec.RunID, self.PID, self.Start
		canWriteExit = true
		if spec.Interactive {
			foreground()
		}
	}
	log, err := os.OpenFile(LogPath(runDir), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fail("open session log: " + err.Error())
	}
	if len(spec.Command) == 0 {
		log.Close()
		return fail("harness provider returned no command")
	}
	cmd := exec.Command(spec.Command[0], spec.Command[1:]...)
	cmd.Dir = spec.Workspace
	cmd.Env = spec.environment(token)
	for key, value := range spec.Env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	cmd.Stdout, cmd.Stderr = log, log
	if spec.Interactive {
		fmt.Fprintf(log, "This run used %s interactively in a terminal; its conversation is in the harness's own session.\n", spec.Harness)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		fmt.Printf("\033]0;%s\007", spec.Label)
	}
	var settledReader, settledWriter *os.File
	if !legacy && spec.Interactive && spec.ObservePiSettlement {
		settledReader, settledWriter, err = observePiSettlement(runDir, cmd)
		if err != nil {
			fmt.Fprintln(log, "shephrd: Pi settlement unavailable:", err)
		} else {
			defer settledReader.Close()
		}
	}
	started := time.Now()
	status := 0
	err = cmd.Start()
	if settledWriter != nil {
		settledWriter.Close()
	}
	if err != nil {
		fmt.Fprintf(log, "\nshephrd: harness failed to start: %v\n", err)
		status = 127
	} else {
		if !legacy {
			record.Session = spec.Session
			if _, err := spec.launchCallback(token, "_ready", append(identity, "--session", spec.Session)...); err != nil {
				fmt.Fprintln(log, "shephrd: record readiness:", err)
			}
		}
		done := make(chan struct{})
		turnCtx := context.Background()
		var cancelPoll context.CancelFunc
		var pollDone chan struct{}
		if settledReader != nil {
			turnCtx, cancelPoll = context.WithCancel(turnCtx)
			defer cancelPoll()
			pollDone = make(chan struct{})
		}
		if spec.Interactive {
			go func() {
				if pollDone != nil {
					defer close(pollDone)
				}
				spec.endTurn(turnCtx, token, cmd.Process, done)
			}()
		}
		err := cmd.Wait()
		close(done)
		if settledReader != nil {
			cancelPoll()
			<-pollDone
			record.PiSettled = readPiSettlement(settledReader)
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			status = exit.ExitCode()
		}
	}
	log.Close()
	record.Status, record.Time = status, time.Now().UTC().Format(time.RFC3339Nano)
	switch {
	case spec.Harness == "codex" && spec.Interactive:
		record.Session = codexInteractiveSession(spec.Home, spec.Workspace, started)
	case spec.Harness == "codex":
		record.Session = codexSession(LogPath(runDir))
	}
	hold := false
	if spec.Interactive && !record.PiSettled {
		ended, err := spec.turnEnded(token)
		hold = err != nil || !ended
		if hold {
			fmt.Printf("\nShephrd run ended without a completed report. Read its log: shephrd task log %s\nPress Enter to leave this terminal.\n", filepath.Base(filepath.Dir(runDir)))
		}
	}
	if err := writeRunJSON(ExitPath(runDir), record); err != nil {
		fmt.Fprintln(os.Stderr, "write exit record:", err)
		return 1
	}
	if hold {
		waitForInputOrSignal()
	}
	return 0
}

// foreground makes the supervisor's process group the terminal's
// foreground group. A terminal that starts its shell under login leaves a
// new group in the background, where the harness stops on its first read.
func foreground() {
	signal.Ignore(syscall.SIGTTOU)
	unix.IoctlSetPointerInt(syscall.Stdin, unix.TIOCSPGRP, syscall.Getpgrp())
	signal.Reset(syscall.SIGTTOU)
}

// shephrd runs one of the supervisor's own commands, keeping its output
// out of the terminal the harness uses.
func (s RunSpec) shephrd(token string, args ...string) error {
	_, err := s.shephrdOutput(token, args...)
	return err
}

func (s RunSpec) shephrdOutput(token string, args ...string) ([]byte, error) {
	return s.callback(context.Background(), token, args...)
}

func (s RunSpec) launchCallback(token, command string, flags ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return s.callback(ctx, token, append([]string{command}, flags...)...)
}

func (s RunSpec) admit(token string, identity []string) error {
	var last error
	for range 2 {
		body, err := s.launchCallback(token, "_started", append([]string{"--launch-protocol", strconv.Itoa(s.LaunchProtocol)}, identity...)...)
		if err == nil {
			var reply struct {
				Run      int64 `json:"run"`
				Admitted bool  `json:"admitted"`
			}
			if json.Unmarshal(body, &reply) == nil && reply.Admitted && reply.Run == s.RunID {
				return nil
			}
			err = errors.New("no matching admission receipt")
		}
		last = err
	}
	return last
}

func (s RunSpec) callback(ctx context.Context, token string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, s.Shephrd, args...)
	if ctx.Done() != nil {
		cmd.WaitDelay = time.Second
	}
	cmd.Env = s.environment(token)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("shephrd %s: %v: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func (s RunSpec) turnEnded(token string) (bool, error) {
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		out, err := s.shephrdOutput(token, "_turn")
		if err == nil {
			var turn struct {
				Ended bool `json:"ended"`
			}
			if err := json.Unmarshal(out, &turn); err == nil {
				return turn.Ended, nil
			} else {
				last = err
			}
		} else {
			last = err
		}
		if attempt < 2 {
			time.Sleep(time.Duration(attempt+1) * 100 * time.Millisecond)
		}
	}
	return false, last
}

// endTurn ends an interactive harness once its turn is reported, or once
// the run is no longer current, after a short grace to finish writing.
func (s RunSpec) endTurn(ctx context.Context, token string, harness *os.Process, done <-chan struct{}) {
	for {
		select {
		case <-done:
			return
		case <-time.After(2 * time.Second):
		}
		out, err := s.callback(ctx, token, "_turn")
		var turn struct {
			Ended bool `json:"ended"`
		}
		if err != nil || json.Unmarshal(out, &turn) != nil || !turn.Ended {
			continue
		}
		select {
		case <-done:
			return
		case <-time.After(TurnGrace):
		}
		harness.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			harness.Kill()
		}
		return
	}
}

func waitForInputOrSignal() {
	input := make(chan struct{})
	go func() {
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		close(input)
	}()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	select {
	case <-input:
	case <-signals:
	}
}

func ReadExit(runDir string) (ExitRecord, bool) {
	body, err := os.ReadFile(ExitPath(runDir))
	if err != nil {
		return ExitRecord{}, false
	}
	var record ExitRecord
	return record, json.Unmarshal(body, &record) == nil
}

// ReadLog returns up to limit bytes from the end of a run's session log.
func ReadLog(runDir string, limit int64) (string, bool, error) {
	file, err := os.Open(LogPath(runDir))
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", false, err
	}
	offset := max(info.Size()-limit, 0)
	buf := make([]byte, info.Size()-offset)
	if _, err := file.ReadAt(buf, offset); err != nil {
		return "", false, err
	}
	return string(buf), offset > 0, nil
}
