package execution

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestStopSetupConfirmsZombieOnlyGroup(t *testing.T) {
	// Keep the orphaned fixture child waitable until after checking the receipt.
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 0, 0, 0, 0); err != nil {
			t.Error(err)
		}
	})
	ctx := context.Background()
	env := HostEnv{Host: "fixture", DataDir: t.TempDir(), Home: t.TempDir()}
	scope := setupScope{
		Host: env.Host, Task: 1, Attempt: 1, Run: 1, Generation: 1,
		Workspace: t.TempDir(), Key: strings.Repeat("1", 64),
	}
	if err := prepareSetup(ctx, env, scope); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() {
		_, err := runSetup(env, setupRequest{Scope: scope, Command: "/bin/sleep 10 & echo $! > child; wait"})
		finished <- err
	}()
	var child int
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		body, _ := os.ReadFile(filepath.Join(scope.Workspace, "child"))
		if pid, err := strconv.Atoi(strings.TrimSpace(string(body))); err == nil && pid > 1 {
			child = pid
			break
		}
	}
	if child == 0 {
		t.Fatal("setup child did not start")
	}
	reaped := false
	t.Cleanup(func() {
		if !reaped {
			_, _ = unix.Wait4(child, nil, 0, nil)
		}
	})
	receipt, err := stopSetupOnHost(ctx, env, scope)
	if runErr := <-finished; runErr != nil {
		t.Fatal(runErr)
	}
	if killErr := syscall.Kill(-receipt.Group.PID, 0); receipt.Group.PID <= 1 || killErr != nil {
		t.Fatalf("fixture group must still be present: group=%+v, probe=%v", receipt.Group, killErr)
	}
	var status unix.WaitStatus
	pid, waitErr := unix.Wait4(child, &status, unix.WNOHANG, nil)
	reaped = pid == child
	if waitErr != nil || !reaped || status.Signal() != unix.SIGKILL {
		t.Fatalf("expected the group kill to leave a zombie child: pid=%d status=%v error=%v", pid, status, waitErr)
	}
	if err != nil || receipt.Phase != setupCancelled {
		t.Fatalf("zombie-only setup group should allow cancellation: phase=%s error=%v", receipt.Phase, err)
	}
}
