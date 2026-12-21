package container

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
)

func Run(ctx context.Context, cfg config.Runtime, args []string, codeDir, store string, alternates, readOnly []string, online bool, stdout, stderr io.Writer) (int, error) {
	docker, err := exec.LookPath("docker")
	if err != nil {
		return 0, fmt.Errorf("isolated runtime requires Docker and a running local Linux daemon: %w", err)
	}
	if os.Getuid() == 0 {
		return 0, fmt.Errorf("run the isolated CLI as a non-root host user so bind-mounted state keeps its ownership")
	}
	endpoint := os.Getenv("DOCKER_HOST")
	if endpoint == "" {
		value, err := exec.CommandContext(ctx, docker, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}").Output()
		if err != nil {
			return 0, fmt.Errorf("cannot inspect the local Docker context: %w", err)
		}
		endpoint = strings.TrimSpace(string(value))
	}
	if !strings.HasPrefix(endpoint, "unix://") {
		return 0, fmt.Errorf("runtime requires a local Docker Unix socket, got %q", endpoint)
	}
	if err := os.MkdirAll(store, 0755); err != nil {
		return 0, err
	}
	dirs := []string{codeDir, store}
	for _, alternate := range alternates {
		if alternate != "" {
			dirs = append(dirs, alternate)
		}
	}
	token := make([]byte, 12)
	if _, err := rand.Read(token); err != nil {
		return 0, err
	}
	name := "doppel-" + hex.EncodeToString(token)
	argv := []string{"run", "--rm", "--pull=never", "--init", "--network=none", "--name", name,
		"--workdir", codeDir, "--env", "DOPPEL_INTERNAL_CONTAINER=1",
		"--env", "DOPPEL_INTERNAL_HOST_PID=" + strconv.Itoa(os.Getpid()),
		"--env", "DOPPEL_INTERNAL_UID=" + strconv.Itoa(os.Getuid()),
		"--env", "DOPPEL_INTERNAL_GID=" + strconv.Itoa(os.Getgid())}
	seen := map[string]bool{}
	for _, dir := range dirs {
		if seen[dir] {
			continue
		}
		seen[dir] = true
		if argv, err = bindMount(argv, dir, ""); err != nil {
			return 0, err
		}
	}
	for _, file := range readOnly {
		if argv, err = bindMount(argv, file, ",readonly"); err != nil {
			return 0, err
		}
	}
	forwardedEnv := map[string]bool{}
	for _, key := range cfg.Env {
		if _, ok := os.LookupEnv(key); ok && !forwardedEnv[key] {
			forwardedEnv[key] = true
			argv = append(argv, "--env", key)
		}
	}
	for _, key := range []string{"DOPPEL_MAX_CONCURRENT_RUNS", "DOPPEL_POOL_SIZE", "DOPPEL_CLONE", "DOPPEL_SQLITE_WRITEBACK", "DOPPEL_NODE_COMPILE_CACHE"} {
		if _, ok := os.LookupEnv(key); ok && !forwardedEnv[key] {
			forwardedEnv[key] = true
			argv = append(argv, "--env", key)
		}
	}
	if online {
		captureName := name + "-capture"
		argv = append(argv, "--mount", "type=volume,source="+captureName+",target=/doppel-capture",
			"--env", "DOPPEL_INTERNAL_CAPTURE_SOCKET=/doppel-capture/relay.sock")
		configPath := filepath.Join(codeDir, "doppel.json")
		for i, arg := range args {
			if arg == "--config" && i+1 < len(args) {
				configPath = args[i+1]
			}
		}
		stop, err := startCapture(ctx, docker, argv, cfg.Image, configPath, name, captureName, stderr)
		if err != nil {
			return 0, err
		}
		defer stop()
	}
	argv = append(argv, cfg.Image)
	argv = append(argv, args...)
	cmd := exec.CommandContext(ctx, docker, argv...)
	cmd.Cancel = func() error {
		dockerQuiet(20*time.Second, docker, "stop", "--time", "15", name)
		return nil
	}
	cmd.WaitDelay = 25 * time.Second
	var diagnostic bytes.Buffer
	cmd.Stdout = stdout
	cmd.Stderr = io.MultiWriter(stderr, &diagnostic)

	err = cmd.Run()
	if err != nil || ctx.Err() != nil {
		dockerQuiet(10*time.Second, docker, "rm", "--force", name)
	}

	var exit *exec.ExitError
	if err == nil {
		return 0, nil
	}
	if errors.As(err, &exit) && exit.ExitCode() >= 0 && exit.ExitCode() <= 2 {
		return exit.ExitCode(), nil
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	return 0, fmt.Errorf("isolated runtime failed (build runtime/Dockerfile locally and check Docker): %s: %w", strings.TrimSpace(diagnostic.String()), err)
}

func bindMount(argv []string, path, options string) ([]string, error) {
	if strings.ContainsAny(path, ",\n\r") {
		return argv, fmt.Errorf("container mount path contains a delimiter: %q", path)
	}
	return append(argv, "--mount", "type=bind,source="+path+",target="+path+options), nil
}

func dockerQuiet(timeout time.Duration, docker string, args ...string) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	exec.CommandContext(ctx, docker, args...).Run()
}
