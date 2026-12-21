package container

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func init() {
	if os.Getenv("DOPPEL_TEST_DOCKER") != "1" || filepath.Base(os.Args[0]) != "docker" {
		return
	}
	switch os.Args[1] {
	case "context":
		fmt.Println("unix:///test-docker.sock")
	case "run":
		if slices.Contains(os.Args, "internal-http-capture") {
			if path := os.Getenv("DOPPEL_TEST_CAPTURE_ARGS"); path != "" {
				os.WriteFile(path, []byte(strings.Join(os.Args[1:], "\n")), 0600)
			}
			fmt.Println(`{"ready":true}`)
			os.Exit(0)
		}
		if path := os.Getenv("DOPPEL_TEST_ARGS"); path != "" {
			os.WriteFile(path, []byte(strings.Join(os.Args[1:], "\n")), 0600)
			os.Exit(0)
		}
		if code := os.Getenv("DOPPEL_TEST_STOP_EXIT"); code != "" {
			stop := make(chan os.Signal, 1)
			signal.Notify(stop, os.Interrupt)
			go func() {
				<-stop
				n, _ := strconv.Atoi(code)
				fmt.Println(`{"error":{"code":"error","message":"context canceled"}}`)
				os.Exit(n)
			}()
		}
		os.WriteFile(os.Getenv("DOPPEL_TEST_PID"), []byte(strconv.Itoa(os.Getpid())), 0600)
		fmt.Println("started")
		time.Sleep(time.Hour)
	case "stop":
		data, _ := os.ReadFile(os.Getenv("DOPPEL_TEST_PID"))
		pid, _ := strconv.Atoi(string(data))
		if pid > 0 {
			if p, err := os.FindProcess(pid); err == nil {
				p.Signal(os.Interrupt)
			}
		}
	case "volume":
		if path := os.Getenv("DOPPEL_TEST_CAPTURE_CLEANUP"); path != "" {
			os.WriteFile(path, []byte("volume removed"), 0600)
		}
	case "rm":
		os.WriteFile(os.Getenv("DOPPEL_TEST_CLEANUP"), []byte("removed"), 0600)
	}
	os.Exit(0)
}

func fakeDocker(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("isolated host runtime requires a non-root Unix host")
	}
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	symlink.Make(t, exe, filepath.Join(dir, "docker"))
	t.Setenv("PATH", dir)
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("DOCKER_CONFIG", dir)
	t.Setenv("DOCKER_CONTEXT", "fake-test-context")
	t.Setenv("DOPPEL_TEST_DOCKER", "1")
	t.Setenv("DOPPEL_TEST_PID", filepath.Join(dir, "pid"))
	t.Setenv("DOPPEL_TEST_CLEANUP", filepath.Join(dir, "removed"))
	return dir
}

func TestRunIsolatesNetworkAndHidesEnvValues(t *testing.T) {
	dir := fakeDocker(t)
	t.Setenv("DOPPEL_TEST_ARGS", filepath.Join(dir, "args"))
	t.Setenv("APP_SECRET", "s3cret-value")
	t.Setenv("DOPPEL_MAX_CONCURRENT_RUNS", "3")
	t.Setenv("DOPPEL_POOL_SIZE", "2")
	t.Setenv("DOPPEL_CLONE", "copy")
	t.Setenv("DOPPEL_SQLITE_WRITEBACK", "1")
	t.Setenv("DOPPEL_NODE_COMPILE_CACHE", "0")
	expect := filepath.Join(dir, "expected.json")
	code, err := Run(context.Background(), config.Runtime{Image: "test", Env: []string{"APP_SECRET"}}, []string{"run", "fork", "--expect", expect}, dir, filepath.Join(dir, "store"), nil, []string{expect}, false, false, os.Stdout, os.Stderr)
	if err != nil || code != 0 {
		t.Fatalf("run: %d %v", code, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(string(data), "\n")
	if !slices.Contains(args, "--rm") {
		t.Fatal("the runtime must remove its container on exit")
	}
	if _, err := os.Stat(os.Getenv("DOPPEL_TEST_CLEANUP")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a successful run issued a redundant docker rm")
	}
	if !slices.Contains(args, "--network=none") || slices.ContainsFunc(args, func(a string) bool {
		return strings.HasPrefix(a, "-p") || strings.HasPrefix(a, "--publish") || strings.HasPrefix(a, "--network=") && a != "--network=none"
	}) {
		t.Fatalf("container must run with --network=none and no published ports: %q", args)
	}
	if !slices.Contains(args, "APP_SECRET") || strings.Contains(string(data), "s3cret-value") {
		t.Fatalf("runtime.env must pass names only, never values: %q", args)
	}
	for _, key := range []string{"DOPPEL_MAX_CONCURRENT_RUNS", "DOPPEL_POOL_SIZE", "DOPPEL_CLONE", "DOPPEL_SQLITE_WRITEBACK", "DOPPEL_NODE_COMPILE_CACHE"} {
		if !slices.Contains(args, key) {
			t.Fatalf("missing forwarded env key %s in %q", key, args)
		}
	}
	if !slices.Contains(args, "type=bind,source="+expect+",target="+expect+",readonly") {
		t.Fatalf("expect file must be mounted read-only: %q", args)
	}
}

func TestCancellationKeepsInnerResult(t *testing.T) {
	dir := fakeDocker(t)
	t.Setenv("DOPPEL_TEST_STOP_EXIT", "2")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	code, err := Run(ctx, config.Runtime{Image: "test"}, []string{"run", "fork"}, dir, filepath.Join(dir, "store"), nil, nil, false, false, cancelWriter{cancel}, os.Stderr)
	if err != nil || code != 2 {
		t.Fatalf("want the inner exit code 2 and no host error, got %d %v", code, err)
	}
}

type cancelWriter struct{ cancel context.CancelFunc }

func (w cancelWriter) Write(b []byte) (int, error) { w.cancel(); return len(b), nil }

func TestCancellationRemovesContainer(t *testing.T) {
	dir := fakeDocker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := Run(ctx, config.Runtime{Image: "test"}, []string{"run", "fork"}, dir, filepath.Join(dir, "store"), nil, nil, false, false, cancelWriter{cancel}, os.Stderr)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "removed")); err != nil {
		t.Fatalf("container survived client cancellation: %v", err)
	}
}

func TestOnlineCaptureNetwork(t *testing.T) {
	dir := fakeDocker(t)
	t.Setenv("DOPPEL_TEST_ARGS", filepath.Join(dir, "args"))
	t.Setenv("DOPPEL_TEST_CAPTURE_ARGS", filepath.Join(dir, "capture-args"))
	_, err := Run(context.Background(), config.Runtime{Image: "test"}, []string{"snapshot", "--record"}, dir, filepath.Join(dir, "store"), nil, nil, true, false, os.Stdout, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(string(data), "\n")
	if !slices.Contains(args, "--network=none") {
		t.Fatalf("app gained network access: %q", args)
	}
	capture, err := os.ReadFile(filepath.Join(dir, "capture-args"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(capture), "--network=bridge") || !strings.Contains(string(capture), "internal-http-capture") {
		t.Fatalf("missing online collector: %s", capture)
	}
	for _, arg := range args {
		if strings.HasPrefix(arg, "--publish") || arg == "-p" {
			t.Fatal("online capture published ports")
		}
	}
}

func TestOnlineCancellationRemovesCaptureVolume(t *testing.T) {
	dir := fakeDocker(t)
	cleanup := filepath.Join(dir, "capture-cleanup")
	t.Setenv("DOPPEL_TEST_CAPTURE_CLEANUP", cleanup)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := Run(ctx, config.Runtime{Image: "test"}, []string{"snapshot", "--record"}, dir, filepath.Join(dir, "store"), nil, nil, true, false, cancelWriter{cancel}, os.Stderr)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want cancellation, got %v", err)
	}
	if _, err := os.Stat(cleanup); err != nil {
		t.Fatalf("capture volume wasn't removed: %v", err)
	}
}

func TestBindMountRejectsDelimiters(t *testing.T) {
	for _, bad := range []string{"/tmp/a,b", "/tmp/a\nb", "/tmp/a\rb"} {
		if _, err := bindMount(nil, bad, ""); err == nil || !strings.Contains(err.Error(), "delimiter") {
			t.Errorf("bindMount(%q) = %v", bad, err)
		}
	}
}

func TestRunRejectsNonUnixDockerHost(t *testing.T) {
	dir := fakeDocker(t)
	t.Setenv("DOCKER_HOST", "tcp://127.0.0.1:2375")
	if _, err := Run(context.Background(), config.Runtime{Image: "test"}, []string{"list"}, dir, filepath.Join(dir, "store"), nil, nil, false, false, os.Stdout, os.Stderr); err == nil || !strings.Contains(err.Error(), "Unix socket") {
		t.Fatalf("expected non-unix DOCKER_HOST rejection, got %v", err)
	}
}
