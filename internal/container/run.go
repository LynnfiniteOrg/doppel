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

func Run(ctx context.Context, cfg config.Runtime, args []string, codeDir, store string, alternates, readOnly []string, online, needsPasswd bool, stdout, stderr io.Writer) (int, error) {
	if os.Getuid() == 0 {
		return 0, fmt.Errorf("run the isolated CLI as a non-root host user so bind-mounted state keeps its ownership")
	}
	endpoint, err := resolveDockerEndpoint(ctx)
	if err != nil {
		return 0, err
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

	var mounts []dockerMount
	seen := map[string]bool{}
	for _, dir := range dirs {
		if seen[dir] {
			continue
		}
		seen[dir] = true
		if err := validateMountPath(dir); err != nil {
			return 0, err
		}
		mounts = append(mounts, dockerMount{Type: "bind", Source: dir, Target: dir})
	}
	for _, file := range readOnly {
		if err := validateMountPath(file); err != nil {
			return 0, err
		}
		mounts = append(mounts, dockerMount{Type: "bind", Source: file, Target: file, ReadOnly: true})
	}

	var forwardedKeys []string
	var forwardedEnv []string
	seenEnv := map[string]bool{}
	for _, key := range cfg.Env {
		if val, ok := os.LookupEnv(key); ok && !seenEnv[key] {
			seenEnv[key] = true
			forwardedKeys = append(forwardedKeys, key)
			forwardedEnv = append(forwardedEnv, key+"="+val)
		}
	}
	for _, key := range []string{"DOPPEL_MAX_CONCURRENT_RUNS", "DOPPEL_POOL_SIZE", "DOPPEL_CLONE", "DOPPEL_SQLITE_WRITEBACK", "DOPPEL_NODE_COMPILE_CACHE"} {
		if val, ok := os.LookupEnv(key); ok && !seenEnv[key] {
			seenEnv[key] = true
			forwardedKeys = append(forwardedKeys, key)
			forwardedEnv = append(forwardedEnv, key+"="+val)
		}
	}

	if !online {
		sockPath := strings.TrimPrefix(endpoint, "unix://")
		code, err := runViaAPI(ctx, sockPath, dockerRunSpec{
			image:       cfg.Image,
			args:        args,
			codeDir:     codeDir,
			mounts:      mounts,
			env:         forwardedEnv,
			uid:         os.Getuid(),
			gid:         os.Getgid(),
			hostPID:     os.Getpid(),
			needsPasswd: needsPasswd,
			name:        name,
		}, stdout, stderr)
		if !errors.Is(err, errFallbackCLI) {
			return code, err
		}
	}

	docker, err := exec.LookPath("docker")
	if err != nil {
		return 0, fmt.Errorf("isolated runtime requires Docker and a running local Linux daemon: %w", err)
	}
	argv := []string{"run", "--rm", "--pull=never", "--init", "--network=none", "--name", name,
		"--workdir", codeDir, "--env", "DOPPEL_INTERNAL_CONTAINER=1",
		"--env", "DOPPEL_INTERNAL_HOST_PID=" + strconv.Itoa(os.Getpid()),
		"--env", "DOPPEL_INTERNAL_UID=" + strconv.Itoa(os.Getuid()),
		"--env", "DOPPEL_INTERNAL_GID=" + strconv.Itoa(os.Getgid())}
	for _, m := range mounts {
		options := ""
		if m.ReadOnly {
			options = ",readonly"
		}
		if argv, err = bindMount(argv, m.Source, options); err != nil {
			return 0, err
		}
	}
	for _, key := range forwardedKeys {
		argv = append(argv, "--env", key)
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

func validateMountPath(path string) error {
	if strings.ContainsAny(path, ",\n\r") {
		return fmt.Errorf("container mount path contains a delimiter: %q", path)
	}
	return nil
}

func bindMount(argv []string, path, options string) ([]string, error) {
	if err := validateMountPath(path); err != nil {
		return argv, err
	}
	return append(argv, "--mount", "type=bind,source="+path+",target="+path+options), nil
}

func dockerQuiet(timeout time.Duration, docker string, args ...string) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	exec.CommandContext(ctx, docker, args...).Run()
}
