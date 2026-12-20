package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/envvars"
	"github.com/LynnfiniteOrg/doppel/internal/lock"
	"github.com/LynnfiniteOrg/doppel/internal/proc"
)

func intPtr(v int) *int { return &v }

func TestResolveMaxConcurrentRuns(t *testing.T) {
	t.Setenv("DOPPEL_MAX_CONCURRENT_RUNS", "")
	p := &Project{Config: &config.Config{}}
	if got, err := p.ResolveMaxConcurrentRuns(nil); err != nil || got != 0 {
		t.Fatalf("default = (%d, %v), want (0, nil)", got, err)
	}
	p.Config.Limits.MaxConcurrentRuns = 3
	if got, err := p.ResolveMaxConcurrentRuns(nil); err != nil || got != 3 {
		t.Fatalf("config = (%d, %v), want (3, nil)", got, err)
	}
	t.Setenv("DOPPEL_MAX_CONCURRENT_RUNS", "2")
	if got, err := p.ResolveMaxConcurrentRuns(nil); err != nil || got != 2 {
		t.Fatalf("env = (%d, %v), want (2, nil)", got, err)
	}
	if got, err := p.ResolveMaxConcurrentRuns(intPtr(5)); err != nil || got != 5 {
		t.Fatalf("override = (%d, %v), want (5, nil)", got, err)
	}
	if got, err := p.ResolveMaxConcurrentRuns(intPtr(0)); err != nil || got != 0 {
		t.Fatalf("override zero = (%d, %v), want (0, nil)", got, err)
	}
	for _, bad := range []*int{intPtr(-1), intPtr(config.MaxConcurrentRunsLimit + 1)} {
		if _, err := p.ResolveMaxConcurrentRuns(bad); !hasCode(err, ErrUsage) {
			t.Fatalf("override %d = %v, want %s", *bad, err, ErrUsage)
		}
	}
	for _, badEnv := range []string{"abc", "-1", strconv.Itoa(config.MaxConcurrentRunsLimit + 1)} {
		t.Setenv("DOPPEL_MAX_CONCURRENT_RUNS", badEnv)
		if _, err := p.ResolveMaxConcurrentRuns(nil); !hasCode(err, ErrUsage) {
			t.Fatalf("env %q = %v, want %s", badEnv, err, ErrUsage)
		}
	}
	t.Setenv("DOPPEL_MAX_CONCURRENT_RUNS", "")
	for _, badCfg := range []int{-1, config.MaxConcurrentRunsLimit + 1} {
		p.Config.Limits.MaxConcurrentRuns = badCfg
		if _, err := p.ResolveMaxConcurrentRuns(nil); !hasCode(err, ErrUsage) {
			t.Fatalf("config %d = %v, want %s", badCfg, err, ErrUsage)
		}
	}
}

func TestAcquireRunSlotCapsConcurrency(t *testing.T) {
	ctx := context.Background()
	p := newStore(t)
	var active, maxSeen atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			release, _, err := p.acquireRunSlot(ctx, 2)
			if err != nil {
				t.Errorf("acquireRunSlot: %v", err)
				return
			}
			defer release()
			cur := active.Add(1)
			for {
				prev := maxSeen.Load()
				if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(25 * time.Millisecond)
			active.Add(-1)
		})
	}
	wg.Wait()
	if got := maxSeen.Load(); got == 0 || got > 2 {
		t.Fatalf("max concurrent slot holders = %d, want in [1, 2]", got)
	}
}

func TestConcurrencySlotHelper(t *testing.T) {
	store := os.Getenv("DOPPEL_TEST_SLOT_STORE")
	if store == "" {
		return
	}
	id := os.Getenv("DOPPEL_TEST_SLOT_ID")
	outFile := os.Getenv("DOPPEL_TEST_SLOT_OUT")
	p := &Project{Store: store}
	release, waited, err := p.acquireRunSlot(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	entry := id + ":enter:" + strconv.FormatInt(waited.Milliseconds(), 10) + "\n"
	f, err := os.OpenFile(outFile, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(entry)
	_ = f.Close()
	time.Sleep(120 * time.Millisecond)
	f, err = os.OpenFile(outFile, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(id + ":leave\n")
	_ = f.Close()
}

func TestAcquireRunSlotCrossProcess(t *testing.T) {
	p := newStore(t)
	outFile := filepath.Join(t.TempDir(), "events.log")
	runChild := func(id string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestConcurrencySlotHelper$")
		cmd.Env = append(os.Environ(),
			"DOPPEL_TEST_SLOT_STORE="+p.Store,
			"DOPPEL_TEST_SLOT_ID="+id,
			"DOPPEL_TEST_SLOT_OUT="+outFile,
		)
		return cmd
	}
	c1 := runChild("p1")
	c2 := runChild("p2")
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for idx, cmd := range []*exec.Cmd{c1, c2} {
		wg.Go(func() {
			if out, err := cmd.CombinedOutput(); err != nil {
				errs[idx] = errors.New(err.Error() + ": " + string(out))
			}
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("child %d: %v", i+1, err)
		}
	}
	raw, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(raw))
	if len(lines) != 4 {
		t.Fatalf("events = %q, want 4 lines", lines)
	}
	firstID, _, _ := strings.Cut(lines[0], ":")
	if !strings.HasPrefix(lines[1], firstID+":leave") {
		t.Fatalf("processes overlapped inside cap=1 slot: %q", lines)
	}
}

func TestAcquireRunSlotCancelAndTimeout(t *testing.T) {
	p := newStore(t)
	dir, err := p.ownStoreDir(".locks", "runs")
	if err != nil {
		t.Fatal(err)
	}
	held, err := lock.Try(filepath.Join(dir, "slot-0.lock"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := p.acquireRunSlot(cancelled, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled = %v, want context.Canceled", err)
	}

	prev := runSlotWait
	runSlotWait = 60 * time.Millisecond
	t.Cleanup(func() { runSlotWait = prev })
	if _, _, err := p.acquireRunSlot(context.Background(), 1); !hasCode(err, ErrConcurrencyBusy) {
		t.Fatalf("busy timeout = %v, want %s", err, ErrConcurrencyBusy)
	}
}

func TestAcquireRunSlotRejectsSymlink(t *testing.T) {
	p := newStore(t)
	outside := t.TempDir()
	locksDir := filepath.Join(p.Store, ".locks")
	if err := os.MkdirAll(locksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkDirectory(t, outside, filepath.Join(locksDir, "runs"))
	if _, _, err := p.acquireRunSlot(context.Background(), 1); err == nil {
		t.Fatal("acquireRunSlot succeeded through symlinked .locks/runs directory")
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("symlink target modified: entries=%v err=%v", entries, err)
	}
}

func isDoppelHelperInvocation() bool {
	return os.Getenv(envvars.Fork) != "" || os.Getenv(envvars.Snapshot) != ""
}

func awaitSignals(t *testing.T, dir string, count int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) >= count {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d/%d signals in %s", len(files), count, dir)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestConcurrencyHelperSetup(t *testing.T) {
	dir, fork := os.Getenv("TEST_SETUP_BARRIER"), os.Getenv(envvars.Fork)
	if dir == "" || fork == "" {
		return
	}
	if err := os.Mkdir(filepath.Join(dir, fork), 0700); err != nil {
		t.Fatal(err)
	}
	awaitSignals(t, dir, 2)
	if err := os.WriteFile(filepath.Join(os.TempDir(), "setup-done"), nil, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrencyHelperApp(t *testing.T) {
	if !isDoppelHelperInvocation() {
		return
	}
	if os.Getenv("TEST_SETUP_BARRIER") != "" && os.Getenv(envvars.Fork) != "" {
		if _, err := os.Stat(filepath.Join(os.TempDir(), "setup-done")); err != nil {
			t.Fatal("app started before its setup", err)
		}
	}
	if dir, fork := os.Getenv("TEST_EARLY_BARRIER"), os.Getenv(envvars.Fork); dir != "" && fork != "" {
		awaitSignals(t, filepath.Join(dir, fork), 1)
		if os.Getenv("TEST_EXIT_BEFORE_READY") != "" {
			os.Exit(2)
		}
		if os.Getenv("TEST_STALL_BEFORE_READY") != "" {
			time.Sleep(20 * time.Second)
			return
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	srv := &http.Server{Handler: mux}
	var (
		ln  net.Listener
		err error
	)
	if sock := os.Getenv(envvars.AppSocket); sock != "" {
		ln, err = listenAppSocket(sock)
	} else {
		ln, err = net.Listen("tcp", net.JoinHostPort("127.0.0.1", os.Getenv(envvars.Port)))
	}
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-sigCtx.Done()
		_ = srv.Close()
	}()
	_ = srv.Serve(ln)
}

func TestConcurrencyHelperScenario(t *testing.T) {
	if !isDoppelHelperInvocation() {
		return
	}
	if dir, fork := os.Getenv("TEST_EARLY_BARRIER"), os.Getenv(envvars.Fork); dir != "" && fork != "" {
		if err := os.WriteFile(filepath.Join(dir, fork, "started"), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
			t.Fatal(err)
		}
	}
	resp, err := http.Get(os.Getenv(envvars.AppURL) + "/ping")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestCheckWithSetupAndConcurrencyLimitOneDoesNotDeadlock(t *testing.T) {
	checkConcurrentSetup(t, false, 1)
}

func TestCheckIsolatedSetupAndEarlyScenario(t *testing.T) {
	checkConcurrentSetup(t, true, 2)
}

func TestEarlyScenarioReadinessFailure(t *testing.T) {
	testEarlyScenarioFailure(t, "TEST_EXIT_BEFORE_READY", "10s", ErrAppExited)
}

func TestEarlyScenarioTimeoutDuringStartup(t *testing.T) {
	testEarlyScenarioFailure(t, "TEST_STALL_BEFORE_READY", "1s", ErrScenarioTimeout)
}

func testEarlyScenarioFailure(t *testing.T, failMode, timeout string, want ErrorCode) {
	t.Helper()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "doppel.json")
	t.Setenv("TEST_EARLY_BARRIER", dir)
	t.Setenv(failMode, "1")
	if err := os.Mkdir(filepath.Join(dir, "trial"), 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{
		"name": "early-failure", "state": map[string]any{"type": "sqlite"},
		"app": map[string]any{"command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperApp$"},
			"ready": map[string]any{"path": "/health", "timeout": "10s"}},
		"scenarios": map[string]any{"a": map[string]any{
			"command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperScenario$"}, "start_early": true, "timeout": timeout,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, raw, 0600); err != nil {
		t.Fatal(err)
	}
	p, err := Open(cfg, filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if _, err := p.Snapshot(ctx, "base", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Fork(ctx, "base", "trial"); err != nil {
		t.Fatal(err)
	}
	runCtx, stop := context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	result, err := p.Run(runCtx, "trial", "a", "")
	if !hasCode(err, want) || runCtx.Err() != nil || result == nil || result.OK || result.Calls["app"] != 0 {
		t.Fatalf("readiness failure returned %+v, %v", result, err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "trial", "started"))
	if err != nil {
		t.Fatal(err)
	}
	if pid, err := strconv.Atoi(string(b)); err != nil || pid < 1 || proc.Alive(pid) {
		t.Fatalf("scenario child %q still active or invalid", b)
	}
}

func checkConcurrentSetup(t *testing.T, overlap bool, limit int) {
	t.Helper()
	if overlap {
		barrier := t.TempDir()
		t.Setenv("TEST_SETUP_BARRIER", barrier)
		t.Setenv("TEST_EARLY_BARRIER", barrier)
	}
	dir := t.TempDir()
	rawCfg, err := json.Marshal(map[string]any{
		"name":  "concurrency-check",
		"state": map[string]any{"type": "sqlite"},
		"app": map[string]any{
			"command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperApp$"},
			"ready":   map[string]any{"path": "/health", "timeout": "10s"},
		},
		"run": map[string]any{
			"setup_isolated": overlap,
			"setup":          [][]string{{os.Args[0], "-test.run=^TestConcurrencyHelperSetup$"}},
		},
		"scenarios": map[string]any{
			"a": map[string]any{"start_early": overlap, "command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperScenario$"}},
			"b": map[string]any{"start_early": overlap, "command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperScenario$"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "doppel.json")
	if err := os.WriteFile(cfgPath, rawCfg, 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Open(cfgPath, filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := p.Snapshot(ctx, "base", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	res, err := p.Check(ctx, CheckOptions{
		Code:              dir,
		Scenarios:         []string{"all"},
		Parallel:          2,
		MaxConcurrentRuns: intPtr(limit),
	})
	if err != nil {
		t.Fatalf("check with setup and limit %d: %v", limit, err)
	}
	for _, s := range res.Scenarios {
		if s.Base == nil || !s.Base.OK || s.Branch == nil || !s.Branch.OK {
			t.Fatalf("scenario did not complete successfully: %+v", s)
		}
	}
	if res.Changed || len(res.Scenarios) != 2 {
		t.Fatalf("unexpected CheckResult: changed=%v scenarios=%d", res.Changed, len(res.Scenarios))
	}
}

func TestConcurrencyLimitResetsWaitOnSlotProgress(t *testing.T) {
	orig := runSlotWait
	runSlotWait = 200 * time.Millisecond
	t.Cleanup(func() { runSlotWait = orig })

	p := &Project{Store: t.TempDir()}
	ctx := context.Background()
	const n = 5
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, _, err := p.acquireRunSlot(ctx, 1)
			if err != nil {
				errs <- err
				return
			}
			time.Sleep(75 * time.Millisecond)
			release()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("expected queued runs to keep advancing past initial deadline, got %v", err)
	}
}

func TestConcurrencyHelperTempPeakScenario(t *testing.T) {
	if !isDoppelHelperInvocation() {
		return
	}
	if err := os.WriteFile(filepath.Join(os.TempDir(), "peak.bin"), make([]byte, 2<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(os.Getenv(envvars.AppURL) + "/ping")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestCheckSerializedTempPeaksDoNotDoubleCount(t *testing.T) {
	dir := t.TempDir()
	rawCfg, err := json.Marshal(map[string]any{
		"name":  "temp-peak-check",
		"state": map[string]any{"type": "sqlite"},
		"app": map[string]any{
			"command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperApp$"},
			"ready":   map[string]any{"path": "/health", "timeout": "10s"},
		},
		"scenarios": map[string]any{
			"default": map[string]any{"command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperTempPeakScenario$"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "doppel.json")
	if err := os.WriteFile(cfgPath, rawCfg, 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Open(cfgPath, filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := p.Snapshot(ctx, "base", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	res, err := p.Check(ctx, CheckOptions{
		Code:              dir,
		MaxConcurrentRuns: intPtr(1),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Cost == nil {
		t.Fatal("CheckResult.Cost = nil")
	}
	sc := res.Scenarios[0].Cost
	if sc == nil {
		t.Fatal("ScenarioCheckResult.Cost = nil")
	}
	if sc.PeakDiskBytes < sc.TotalDiskBytes+(2<<20)-(256<<10) || sc.PeakDiskBytes >= sc.TotalDiskBytes+(3<<20) {
		t.Fatalf("serialized PeakDiskBytes = %d (total=%d), want one 2 MiB excursion, not summed 4 MiB", sc.PeakDiskBytes, sc.TotalDiskBytes)
	}
	if res.Cost.PeakDiskBytes >= res.Cost.TotalDiskBytes+(3<<20) {
		t.Fatalf("top-level serialized PeakDiskBytes = %d (total=%d), want < total+3MiB", res.Cost.PeakDiskBytes, res.Cost.TotalDiskBytes)
	}
}

func TestConcurrencyHelperConcurrentTempPeakScenario(t *testing.T) {
	if !isDoppelHelperInvocation() {
		return
	}
	barrier := os.Getenv("TEST_PEAK_BARRIER_DIR")
	side := os.Getenv("DOPPEL_FORK")
	isBase := strings.Contains(side, "base")
	if isBase {
		if err := os.WriteFile(filepath.Join(os.Getenv(envvars.FilesDir), "peak-files.bin"), make([]byte, 2<<20), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := os.WriteFile(filepath.Join(os.TempDir(), "peak.bin"), make([]byte, 2<<20), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(barrier, side), []byte("ready"), 0o644); err != nil {
		t.Fatal(err)
	}
	reached := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		entries, err := os.ReadDir(barrier)
		if err == nil && len(entries) >= 2 {
			reached = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !reached {
		t.Fatalf("timed out waiting for peer at %s", barrier)
	}
	if isBase {
		time.Sleep(150 * time.Millisecond)
	}
	resp, err := http.Get(os.Getenv(envvars.AppURL) + "/ping")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestCheckConcurrentTempPeaksCaptureSimultaneousFiles(t *testing.T) {
	baseDir := t.TempDir()
	branchDir := t.TempDir()
	barrier := t.TempDir()
	writeCfg := func(dir string) string {
		rawCfg, err := json.Marshal(map[string]any{
			"name":  "concurrent-peak-check",
			"state": map[string]any{"type": "sqlite"},
			"env":   map[string]any{"TEST_PEAK_BARRIER_DIR": barrier},
			"app": map[string]any{
				"command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperApp$"},
				"ready":   map[string]any{"path": "/health", "timeout": "10s"},
			},
			"scenarios": map[string]any{
				"default": map[string]any{"command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperConcurrentTempPeakScenario$"}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(dir, "doppel.json")
		if err := os.WriteFile(cfgPath, rawCfg, 0o644); err != nil {
			t.Fatal(err)
		}
		return cfgPath
	}
	baseCfg := writeCfg(baseDir)
	writeCfg(branchDir)

	p, err := Open(baseCfg, filepath.Join(baseDir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := p.Snapshot(ctx, "base", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	res, err := p.Check(ctx, CheckOptions{
		Code:              branchDir,
		MaxConcurrentRuns: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	sc := res.Scenarios[0].Cost
	if sc == nil || res.Cost == nil {
		t.Fatalf("missing cost: %+v", res)
	}
	if sc.TotalDiskBytes < 2<<20 {
		t.Fatalf("TotalDiskBytes = %d, want >= 2MiB from base DOPPEL_FILES_DIR", sc.TotalDiskBytes)
	}
	wantMin := sc.TotalDiskBytes + (2 << 20) - (256 << 10)
	if sc.PeakDiskBytes < wantMin {
		t.Fatalf("concurrent PeakDiskBytes = %d (total=%d), want simultaneous >= %d", sc.PeakDiskBytes, sc.TotalDiskBytes, wantMin)
	}
	if res.Cost.PeakDiskBytes < wantMin {
		t.Fatalf("top-level concurrent PeakDiskBytes = %d, want >= %d", res.Cost.PeakDiskBytes, wantMin)
	}
}

func TestConcurrencyHelperSeedFiles(t *testing.T) {
	if !isDoppelHelperInvocation() {
		return
	}
	if err := os.WriteFile(filepath.Join(os.Getenv(envvars.FilesDir), "payload.bin"), make([]byte, 4<<20), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrencyHelperDeleteThenTempScenario(t *testing.T) {
	if !isDoppelHelperInvocation() {
		return
	}
	if err := os.Remove(filepath.Join(os.Getenv(envvars.FilesDir), "payload.bin")); err != nil {
		t.Fatal(err)
	}
	barrier := os.Getenv("TEST_PEAK_BARRIER_DIR")
	side := os.Getenv(envvars.Fork)
	if err := os.WriteFile(filepath.Join(barrier, side), []byte("deleted"), 0o644); err != nil {
		t.Fatal(err)
	}
	reached := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		entries, err := os.ReadDir(barrier)
		if err == nil && len(entries) >= 2 {
			reached = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !reached {
		t.Fatalf("timed out waiting for peer at %s", barrier)
	}
	if strings.Contains(side, "base") {
		time.Sleep(200 * time.Millisecond)
	} else {
		if err := os.WriteFile(filepath.Join(os.TempDir(), "temp-peak.bin"), make([]byte, 6<<20), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	resp, err := http.Get(os.Getenv(envvars.AppURL) + "/ping")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestCheckConcurrentPeakDoesNotCountDeletedFiles(t *testing.T) {
	baseDir := t.TempDir()
	branchDir := t.TempDir()
	barrier := t.TempDir()
	writeCfg := func(dir string) string {
		rawCfg, err := json.Marshal(map[string]any{
			"name":  "deleted-peak-check",
			"state": map[string]any{"type": "sqlite"},
			"env":   map[string]any{"TEST_PEAK_BARRIER_DIR": barrier},
			"snapshot": map[string]any{
				"seed": [][]string{{os.Args[0], "-test.run=^TestConcurrencyHelperSeedFiles$"}},
			},
			"app": map[string]any{
				"command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperApp$"},
				"ready":   map[string]any{"path": "/health", "timeout": "10s"},
			},
			"scenarios": map[string]any{
				"default": map[string]any{"command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperDeleteThenTempScenario$"}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(dir, "doppel.json")
		if err := os.WriteFile(cfgPath, rawCfg, 0o644); err != nil {
			t.Fatal(err)
		}
		return cfgPath
	}
	baseCfg := writeCfg(baseDir)
	writeCfg(branchDir)

	p, err := Open(baseCfg, filepath.Join(baseDir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := p.Snapshot(ctx, "base", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	res, err := p.Check(ctx, CheckOptions{
		Code:              branchDir,
		MaxConcurrentRuns: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	sc := res.Scenarios[0].Cost
	if sc == nil || res.Cost == nil {
		t.Fatalf("missing cost: %+v", res)
	}
	if sc.PeakDiskBytes < 8<<20 || sc.PeakDiskBytes >= 9<<20 {
		t.Fatalf("concurrent PeakDiskBytes = %d (total=%d), want ~8 MiB initial peak without counting deleted peer payload", sc.PeakDiskBytes, sc.TotalDiskBytes)
	}
}

func TestConcurrencyHelperSerialTempOrRetainScenario(t *testing.T) {
	if !isDoppelHelperInvocation() {
		return
	}
	orderDir := os.Getenv("TEST_SERIAL_ORDER_DIR")
	f, err := os.OpenFile(filepath.Join(orderDir, "first"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	switch {
	case err == nil:
		_ = f.Close()
		if err := os.WriteFile(filepath.Join(os.TempDir(), "serial-temp.bin"), make([]byte, 3<<20), 0o644); err != nil {
			t.Fatal(err)
		}
	case errors.Is(err, os.ErrExist):
		if err := os.WriteFile(filepath.Join(os.Getenv(envvars.FilesDir), "serial-retained.bin"), make([]byte, 3<<20), 0o644); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal(err)
	}
	resp, err := http.Get(os.Getenv(envvars.AppURL) + "/ping")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestCheckSerialSavedComparisonPeakMatchesMeasuredLivePeak(t *testing.T) {
	dir := t.TempDir()
	orderDir := t.TempDir()
	rawCfg, err := json.Marshal(map[string]any{
		"name":  "serial-saved-peak",
		"state": map[string]any{"type": "sqlite"},
		"env":   map[string]any{"TEST_SERIAL_ORDER_DIR": orderDir},
		"app": map[string]any{
			"command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperApp$"},
			"ready":   map[string]any{"path": "/health", "timeout": "10s"},
		},
		"scenarios": map[string]any{
			"default": map[string]any{"command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperSerialTempOrRetainScenario$"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "doppel.json")
	if err := os.WriteFile(cfgPath, rawCfg, 0o644); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(dir, "store")
	p, err := Open(cfgPath, store)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := p.Snapshot(ctx, "base", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	res, err := p.Check(ctx, CheckOptions{
		Code:              dir,
		Control:           ControlOff,
		MaxConcurrentRuns: intPtr(1),
	})
	if err != nil {
		t.Fatal(err)
	}
	sc := res.Scenarios[0].Cost
	diffCost := res.Scenarios[0].Diff.Cost
	if sc == nil || diffCost == nil {
		t.Fatalf("missing cost: %+v", res.Scenarios[0])
	}
	if sc.TotalDiskBytes < 3<<20 || sc.PeakDiskBytes >= sc.TotalDiskBytes+(1<<20) {
		t.Fatalf("scenario cost = %+v, want peak near total ~3 MiB", sc)
	}
	if diffCost.PeakDiskBytes >= diffCost.TotalDiskBytes+(1<<20) {
		t.Fatalf("diff cost = %+v, want live measured peak near total ~3 MiB without added excursion", diffCost)
	}
	entries, err := os.ReadDir(filepath.Join(store, "history", "comparisons"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("comparisons dir entries = %v, err = %v", entries, err)
	}
	var saved ComparisonHistory
	if err := readJSON(filepath.Join(store, "history", "comparisons", entries[0].Name()), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Cost == nil || saved.Cost.PeakDiskBytes != diffCost.PeakDiskBytes || saved.Cost.PeakDiskBytes >= saved.Cost.TotalDiskBytes+(1<<20) {
		t.Fatalf("saved comparison cost = %+v, want PeakDiskBytes=%d", saved.Cost, diffCost.PeakDiskBytes)
	}
}

func TestDiskTrackerSetMeasuresLiveActiveSibling(t *testing.T) {
	forkA := t.TempDir()
	tempA := t.TempDir()
	payload := filepath.Join(forkA, "payload.bin")
	if err := os.WriteFile(payload, make([]byte, 4<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	dt := newDiskTracker()
	dt.set("a", dirBytes(forkA))
	dt.enterRun("a", forkA, tempA)
	if err := os.Remove(payload); err != nil {
		t.Fatal(err)
	}
	dt.set("b", 2<<20)
	if got := dt.peakBytes(); got >= 5<<20 {
		t.Fatalf("peakBytes = %d, want < 5 MiB without counting deleted active sibling bytes", got)
	}
}

func TestConcurrencyHelperDeleteAndDivergeScenario(t *testing.T) {
	if !isDoppelHelperInvocation() {
		return
	}
	if err := os.Remove(filepath.Join(os.Getenv(envvars.FilesDir), "payload.bin")); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("TEST_SIDE") == "branch" {
		if err := os.WriteFile(filepath.Join(os.Getenv(envvars.FilesDir), "diff.txt"), []byte("branch-diverged\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	resp, err := http.Get(os.Getenv(envvars.AppURL) + "/ping")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestCheckAutoControlPeakDoesNotAddDeletedInitialBytes(t *testing.T) {
	baseDir := t.TempDir()
	branchDir := t.TempDir()
	writeCfg := func(dir, side string) string {
		rawCfg, err := json.Marshal(map[string]any{
			"name":  "autocontrol-peak-check",
			"state": map[string]any{"type": "sqlite"},
			"env":   map[string]any{"TEST_SIDE": side},
			"snapshot": map[string]any{
				"seed": [][]string{{os.Args[0], "-test.run=^TestConcurrencyHelperSeedFiles$"}},
			},
			"app": map[string]any{
				"command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperApp$"},
				"ready":   map[string]any{"path": "/health", "timeout": "10s"},
			},
			"scenarios": map[string]any{
				"default": map[string]any{"command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperDeleteAndDivergeScenario$"}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(dir, "doppel.json")
		if err := os.WriteFile(cfgPath, rawCfg, 0o644); err != nil {
			t.Fatal(err)
		}
		return cfgPath
	}
	baseCfg := writeCfg(baseDir, "base")
	writeCfg(branchDir, "branch")

	p, err := Open(baseCfg, filepath.Join(baseDir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := p.Snapshot(ctx, "base", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	res, err := p.Check(ctx, CheckOptions{
		Code:              branchDir,
		Control:           ControlAuto,
		MaxConcurrentRuns: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Scenarios) != 1 || res.Scenarios[0].Control == nil {
		t.Fatalf("expected ControlAuto to run control fork: %+v", res.Scenarios)
	}
	sc := res.Scenarios[0].Cost
	if sc == nil || res.Cost == nil {
		t.Fatalf("missing cost: %+v", res)
	}
	if sc.PeakDiskBytes < 8<<20 || sc.PeakDiskBytes >= 10<<20 {
		t.Fatalf("scenario PeakDiskBytes = %d, want [8 MiB, 10 MiB) without adding control initialDisk after deleted runs", sc.PeakDiskBytes)
	}
	if res.Cost.PeakDiskBytes < 8<<20 || res.Cost.PeakDiskBytes >= 10<<20 {
		t.Fatalf("overall PeakDiskBytes = %d, want [8 MiB, 10 MiB)", res.Cost.PeakDiskBytes)
	}
}
