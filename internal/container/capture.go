package container

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"time"
)

func startCapture(ctx context.Context, docker string, common []string, image, configPath, appName, name string, stderr io.Writer) (func(), error) {
	args := append([]string(nil), common...)
	for i, arg := range args {
		if arg == "--network=none" {
			args[i] = "--network=bridge"
		}
		if i > 0 && args[i-1] == "--name" && arg == appName {
			args[i] = name
		}
	}
	args = append(args, "--env", "DOPPEL_INTERNAL_CAPTURE_SERVER=1", "--env", "DOPPEL_INTERNAL_CAPTURE_VOLUME=1", image, "internal-http-capture", "--config", configPath, "--json")
	cmd := exec.CommandContext(ctx, docker, args...)
	var diagnostic captureDiagnostic
	cmd.Stderr = io.MultiWriter(stderr, &diagnostic)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	cleanup := func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		exec.CommandContext(cctx, docker, "rm", "--force", name).Run()
		select {
		case <-done:
		case <-time.After(time.Second):
			cmd.Process.Kill()
		}
		exec.CommandContext(cctx, docker, "volume", "rm", name).Run()
	}
	ready := make(chan error, 1)
	go func() {
		var state struct {
			Ready bool `json:"ready"`
		}
		err := json.NewDecoder(stdout).Decode(&state)
		if err == nil && !state.Ready {
			err = fmt.Errorf("capture relay did not become ready")
		}
		ready <- err
	}()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case err := <-ready:
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("start capture relay: %w: %s", err, diagnostic.String())
		}
	case <-ctx.Done():
		cleanup()
		return nil, ctx.Err()
	case <-timer.C:
		cleanup()
		return nil, fmt.Errorf("capture relay startup timed out")
	}
	return cleanup, nil
}

type captureDiagnostic struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (d *captureDiagnostic) Write(b []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.buffer.Write(b)
}
func (d *captureDiagnostic) String() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.buffer.String()
}
