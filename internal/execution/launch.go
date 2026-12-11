package execution

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"shephrd/internal/coord"
	"shephrd/internal/fault"
)

type LaunchReceipt struct {
	RunID     int64  `json:"run_id"`
	Phase     string `json:"phase"`
	At        string `json:"at"`
	Provider  string `json:"provider,omitempty"`
	Endpoint  string `json:"endpoint,omitempty"`
	ErrorKind string `json:"error_kind,omitempty"`
}

const openFailed = "launch_open_failed"

func launchPath(dir string) string { return filepath.Join(dir, "launch.json") }

func (r *LaunchReceipt) write(dir, phase string) error {
	r.Phase, r.At = phase, time.Now().UTC().Format(time.RFC3339Nano)
	return writeRunJSON(launchPath(dir), r)
}

func (r *LaunchReceipt) fail(dir, operation string, err error) error {
	r.ErrorKind = operation + ":" + fault.As(err).Kind
	if journalErr := r.write(dir, "failed"); journalErr != nil {
		return fault.New("launch_journal_failed", "%s: %v (record failure: %v)", operation, err, journalErr)
	}
	return err
}

func launchOnHost(ctx context.Context, env HostEnv, req LaunchRequest) (LaunchResponse, error) {
	if req.Spec.LaunchProtocol != coord.LaunchProtocol || req.Spec.RunID < 1 {
		return LaunchResponse{}, fault.New("launch_protocol", "host launch requires protocol %d and a run ID", coord.LaunchProtocol)
	}
	if err := env.installedCLI(); err != nil {
		return LaunchResponse{}, err
	}
	if err := os.MkdirAll(req.RunDir, 0o700); err != nil {
		return LaunchResponse{}, err
	}
	req.Spec.Shephrd, req.Spec.Config, req.Spec.Path, req.Spec.Home, req.Spec.Account = env.CLIPath, env.Config, env.Path, env.Home, env.Account
	receipt := LaunchReceipt{RunID: req.Spec.RunID, Provider: env.Presentation}
	if receipt.Provider == "" {
		receipt.Provider = "headless"
	}
	if err := os.WriteFile(BriefPath(req.RunDir), []byte(req.Brief), 0o600); err != nil {
		return LaunchResponse{}, receipt.fail(req.RunDir, "prepare", err)
	}
	if err := writeRunJSON(filepath.Join(req.RunDir, "run.json"), req.Spec); err != nil {
		return LaunchResponse{}, receipt.fail(req.RunDir, "prepare", err)
	}
	if err := os.WriteFile(tokenPath(req.RunDir), []byte(req.Token), 0o600); err != nil {
		return LaunchResponse{}, receipt.fail(req.RunDir, "prepare", err)
	}
	if err := receipt.write(req.RunDir, "prepared"); err != nil {
		return LaunchResponse{}, err
	}
	if receipt.Provider != "headless" {
		if err := receipt.write(req.RunDir, "opening"); err != nil {
			return LaunchResponse{}, err
		}
		resp, err := presentation(ctx, env, PresentationRequest{Operation: "open", Title: req.Title, Workspace: req.Spec.Workspace})
		if err != nil {
			err = receipt.fail(req.RunDir, "open", err)
			return LaunchResponse{}, fault.New(openFailed, "%v", err)
		}
		receipt.Endpoint = resp.Endpoint
		if err := os.WriteFile(endpointPath(req.RunDir), []byte(resp.Endpoint), 0o600); err != nil {
			return LaunchResponse{}, receipt.fail(req.RunDir, "open", err)
		}
		if err := receipt.write(req.RunDir, "opened"); err != nil {
			return LaunchResponse{}, err
		}
	}
	if err := receipt.write(req.RunDir, "dispatching"); err != nil {
		return LaunchResponse{}, err
	}
	var err error
	if receipt.Provider == "headless" {
		err = spawnSupervisor(req.RunDir, env.Self, req.Spec)
	} else {
		command := "clear; exec " + shellQuote(env.Self) + " _run " + shellQuote(req.RunDir)
		_, err = presentation(ctx, env, PresentationRequest{Operation: "run", Command: command, Endpoint: receipt.Endpoint})
	}
	if err != nil {
		return LaunchResponse{}, receipt.fail(req.RunDir, "dispatch", err)
	}
	return LaunchResponse{Endpoint: receipt.Endpoint}, receipt.write(req.RunDir, "send_acked")
}

func writeRunJSON(path string, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := file.Write(body); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
