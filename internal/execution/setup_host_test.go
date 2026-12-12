package execution

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"shephrd/internal/fault"
)

func TestSetupReceiptRefusesReplayAndDifferentAttempt(t *testing.T) {
	ctx := context.Background()
	env := HostEnv{Host: "fixture", DataDir: t.TempDir(), Home: t.TempDir()}
	scope := setupScope{
		Host: env.Host, Task: 1, Attempt: 1, Run: 1, Generation: 1,
		Workspace: t.TempDir(), Key: strings.Repeat("1", 64),
	}
	if err := prepareSetup(ctx, env, scope); err != nil {
		t.Fatal(err)
	}
	wrong := scope
	wrong.Attempt++
	if _, err := stopSetupOnHost(ctx, env, wrong); err == nil || fault.As(err).Kind != "setup_identity" {
		t.Fatalf("different attempt could stop setup: %v", err)
	}
	req := setupRequest{Scope: scope, Command: "echo once >> trace"}
	if receipt, err := runSetup(env, req); err != nil || receipt.Phase != setupCompleted {
		t.Fatalf("setup: %+v, %v", receipt, err)
	}
	if err := prepareSetup(ctx, env, scope); err == nil || fault.As(err).Kind != "setup_identity" {
		t.Fatalf("prepare replay replaced the receipt: %v", err)
	}
	if _, err := runSetup(env, req); err == nil || fault.As(err).Kind != "setup_identity" {
		t.Fatalf("setup replay was not refused: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(scope.Workspace, "trace"))
	if err != nil || string(body) != "once\n" {
		t.Fatalf("setup trace: %q, %v", body, err)
	}
}
