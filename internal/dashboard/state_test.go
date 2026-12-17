package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
	"github.com/LynnfiniteOrg/doppel/internal/lock"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func put(t *testing.T, path string, value any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
}

func forkLockFile(t *testing.T, store, fork string) string {
	t.Helper()
	dir := filepath.Join(store, "forks", ".locks")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, engine.ForkLockName(fork))
}
func fixture(t *testing.T) (string, string, engine.RunResult) {
	t.Helper()
	root := t.TempDir()
	store := filepath.Join(root, ".doppel")
	put(t, filepath.Join(store, "forks", "agent", "fork.json"), engine.ForkMeta{Name: "agent", Snapshot: "base", CreatedAt: time.Now()})
	r := engine.RunResult{Fork: "agent", Run: 1, OK: true, StartedAt: time.Now().UTC(), Scenario: "book"}
	return root, store, r
}
func TestHistoryDedupAndPruned(t *testing.T) {
	root, store, r := fixture(t)
	put(t, filepath.Join(store, "history", "runs", "one.json"), engine.RunHistory{SchemaVersion: 1, RunResult: r})
	put(t, filepath.Join(store, "forks", "agent", "runs", "0001", "run.json"), r)
	put(t, filepath.Join(store, "history", "comparisons", "one.json"), engine.ComparisonHistory{SchemaVersion: 1, A: "main", B: "agent", Equal: false, CreatedAt: time.Now(), Changes: map[string]int{"database": 1, "calls": 0, "emails": 0, "responses": 0, "blocked": 0, "setup": 0}})
	s := collect([]string{root}, "")
	if len(s.Runs) != 1 || len(s.Comparisons) != 1 {
		t.Fatalf("unexpected state: %+v", s.State)
	}
	id := s.Runs[0].ID
	if err := os.RemoveAll(filepath.Join(store, "forks")); err != nil {
		t.Fatal(err)
	}
	s = collect([]string{root}, "")
	if len(s.Runs) != 1 || s.Runs[0].ID != id || len(s.Comparisons) != 1 {
		t.Fatalf("history lost: %+v", s.State)
	}

	r.StartedAt = r.StartedAt.Add(time.Second)
	put(t, filepath.Join(store, "forks", "agent", "fork.json"), engine.ForkMeta{Name: "agent"})
	put(t, filepath.Join(store, "forks", "agent", "runs", "0001", "run.json"), r)
	if s = collect([]string{root}, ""); len(s.Runs) != 2 {
		t.Fatalf("fork reuse merged: %+v", s.Runs)
	}
}
func TestActivity(t *testing.T) {
	root, store, r := fixture(t)
	dir := filepath.Join(store, "forks", "agent")
	lockPath := filepath.Join(store, engine.ForkLockRelPath("agent"))
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(dir, "runs", "0001", "active.json"), engine.ActiveRun{SchemaVersion: 1, PID: os.Getpid(), RunResult: r})
	put(t, filepath.Join(filepath.Dir(lockPath), "agent.pid"), os.Getpid())
	s := collect([]string{root}, "")
	if s.Runs[0].Status != "interrupted" || s.Forks[0].Status != "idle" {
		t.Fatal(s.State)
	}
	shared, err := lock.Try(lockPath, false)
	if err != nil {
		t.Fatal(err)
	}
	s = collect([]string{root}, "")
	shared.Unlock()
	if s.Runs[0].Status == "running" || s.Forks[0].Status != "busy" {
		t.Fatal(s.State)
	}
	held, err := lock.Try(lockPath, true)
	if err != nil {
		t.Fatal(err)
	}
	s = collect([]string{root}, "")
	held.Unlock()
	if s.Runs[0].Status != "running" || s.Forks[0].PID != os.Getpid() {
		t.Fatal(s.State)
	}
	put(t, filepath.Join(dir, "runs", "0001", "active.json"), engine.ActiveRun{SchemaVersion: 1, PID: -1, RunResult: r})
	held, err = lock.Try(lockPath, true)
	if err != nil {
		t.Fatal(err)
	}
	s = collect([]string{root}, "")
	held.Unlock()
	if s.Runs[0].Status == "running" {
		t.Fatal(s.State)
	}
}
func TestPartialAndSymlink(t *testing.T) {
	root, store, r := fixture(t)
	outside := t.TempDir()
	put(t, filepath.Join(store, "forks", "agent", "runs", "0001", "run.json"), r)
	put(t, filepath.Join(outside, "forks", "secret", "fork.json"), engine.ForkMeta{Name: "secret"})
	symlink.Make(t, outside, filepath.Join(root, "escape"))
	symlink.Make(t, outside, filepath.Join(store, "forks", "escape"))
	bad := filepath.Join(store, "history", "runs", "partial.json")
	put(t, bad, r)
	os.WriteFile(bad, []byte(`{"schema_version":`), 0600)
	s := collect([]string{root}, "")
	if len(s.Stores) != 1 || len(s.Forks) != 1 || len(s.Runs) != 1 || len(s.Warnings) == 0 {
		t.Fatal(s.State)
	}
	if _, err := os.Stat(filepath.Join(store, "forks", ".locks")); !os.IsNotExist(err) {
		t.Fatalf("read created a lock: %v", err)
	}
}
func TestHTTPBoundaries(t *testing.T) {
	root, store, r := fixture(t)
	put(t, filepath.Join(store, "forks", "agent", "runs", "0001", "run.json"), r)
	h := handler(Options{Roots: []string{root}}, "127.0.0.1:7845")
	for _, tc := range []struct {
		method, path, host, origin, site string
		code                             int
	}{
		{"GET", "/api/state", "127.0.0.1:7845", "", "", 200},
		{"GET", "/api/state", "localhost:7845", "http://localhost:7845", "same-origin", 200},
		{"GET", "/api/state", "evil.example:7845", "", "", 403},
		{"GET", "/api/state", "127.0.0.1:9999", "", "", 403},
		{"GET", "/api/state", "127.0.0.1:7845", "https://evil.example", "", 403},
		{"GET", "/api/state", "127.0.0.1:7845", "", "cross-site", 403},
		{"POST", "/api/state", "127.0.0.1:7845", "", "", 405},
		{"OPTIONS", "/api/state", "127.0.0.1:7845", "", "", 405},
		{"GET", "/api/run?id=../../run.json", "127.0.0.1:7845", "", "", 404},
		{"GET", "/api/comparison?id=/etc/passwd", "127.0.0.1:7845", "", "", 404},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Host = tc.host
		req.Header.Set("Origin", tc.origin)
		req.Header.Set("Sec-Fetch-Site", tc.site)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.code {
			t.Errorf("%+v: %d %s", tc, w.Code, w.Body.String())
		}
	}
	s := collect([]string{root}, "")
	req := httptest.NewRequest("GET", "/api/run?id="+s.Runs[0].ID, nil)
	req.Host = "127.0.0.1:7845"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var detail runDetail
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil || len(detail.Logs) != 3 {
		t.Fatalf("detail: %v %s", err, w.Body.String())
	}
}

func TestServeLoopbackAndCancel(t *testing.T) {
	for _, address := range []string{"0.0.0.0:0", "example.com:0", "192.168.1.1:0", ":0"} {
		if err := Serve(context.Background(), Options{Listen: address}, func(Startup) error { return nil }); err == nil {
			t.Errorf("accepted %s", address)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := Serve(ctx, Options{Listen: "127.0.0.1:0", Roots: []string{t.TempDir()}}, func(s Startup) error {
		if strings.HasSuffix(s.URL, ":0") || len(s.Roots) != 1 {
			t.Errorf("startup: %+v", s)
		}
		cancel()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRunLogsRemainAnchoredDuringStoreReplacement(t *testing.T) {
	root, store, r := fixture(t)
	dir := filepath.Join(store, "forks", "agent", "runs", "0001")
	put(t, filepath.Join(dir, "run.json"), r)
	if err := os.WriteFile(filepath.Join(dir, "app.log"), []byte("INSIDE_SELECTED_ROOT"), 0600); err != nil {
		t.Fatal(err)
	}
	initial := collect([]string{root}, "")
	s := collect([]string{root}, "", initial.Runs[0].ID)
	outside := t.TempDir()
	outsideDir := filepath.Join(outside, "forks", "agent", "runs", "0001")
	put(t, filepath.Join(outsideDir, "run.json"), r)
	if err := os.WriteFile(filepath.Join(outsideDir, "app.log"), []byte("OUTSIDE_SELECTED_ROOT"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(store, store+"-original"); err != nil {
		t.Fatal(err)
	}
	symlink.Make(t, outside, store)
	if got := s.runs[initial.Runs[0].ID].Logs["app"]; got != "INSIDE_SELECTED_ROOT" {
		t.Fatalf("logs were not collected inside the anchored root: %q", got)
	}

	req := httptest.NewRequest("GET", "/api/run?id="+initial.Runs[0].ID, nil)
	req.Host = "127.0.0.1:7845"
	w := httptest.NewRecorder()
	handler(Options{Roots: []string{root}}, "127.0.0.1:7845").ServeHTTP(w, req)
	if w.Code != 404 || strings.Contains(w.Body.String(), "OUTSIDE_SELECTED_ROOT") {
		t.Fatalf("escaped selected root: %d %s", w.Code, w.Body.String())
	}
}

func TestContainerActivityUsesHostOwner(t *testing.T) {
	root, store, r := fixture(t)
	dir := filepath.Join(store, "forks", "agent")
	lockPath := filepath.Join(store, engine.ForkLockRelPath("agent"))
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		t.Fatal(err)
	}
	held, err := lock.Try(lockPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()

	marker := engine.ActiveRun{SchemaVersion: 1, PID: -1, Container: true, HostPID: os.Getpid(), RunResult: r}
	put(t, filepath.Join(dir, "runs", "0001", "active.json"), marker)
	s := collect([]string{root}, "")
	if s.Runs[0].Status != "running" || s.Forks[0].PID != os.Getpid() {
		t.Fatal(s.State)
	}

	marker.PID, marker.HostPID = os.Getpid(), -1
	put(t, filepath.Join(dir, "runs", "0001", "active.json"), marker)
	if s = collect([]string{root}, ""); s.Runs[0].Status == "running" {
		t.Fatal(s.State)
	}
}

func TestIncompleteComparisonsDoNotAffectStatistics(t *testing.T) {
	for _, missing := range []string{"equal", "created_at", "a", "b", "changes"} {
		t.Run(missing, func(t *testing.T) {
			root, store, _ := fixture(t)
			value := map[string]any{"schema_version": 1, "a": "main", "b": "agent", "equal": true, "created_at": time.Now(), "changes": map[string]int{"database": 0, "calls": 0, "emails": 0, "responses": 0, "blocked": 0, "setup": 0}}
			delete(value, missing)
			put(t, filepath.Join(store, "history", "comparisons", "incomplete.json"), value)
			put(t, filepath.Join(store, "history", "comparisons", "empty.json"), map[string]int{"schema_version": 1})
			s := collect([]string{root}, "")
			if len(s.Comparisons) != 0 || len(s.Warnings) == 0 {
				t.Fatal(s.State)
			}
		})
	}
	root, store, _ := fixture(t)
	for name, verdict := range map[string]bool{"same": true, "different": false} {
		put(t, filepath.Join(store, "history", "comparisons", name+".json"), engine.ComparisonHistory{SchemaVersion: 1, A: "main", B: "agent", Equal: verdict, CreatedAt: time.Now(), Changes: map[string]int{"database": 0, "calls": 0, "emails": 0, "responses": 0, "blocked": 0, "setup": 0}})
	}
	s := collect([]string{root}, "")
	if len(s.Comparisons) != 2 || s.Comparisons[0].Equal == s.Comparisons[1].Equal {
		t.Fatal(s.State)
	}
}

func TestStorePoolReadyDiskAndCost(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, ".doppel")
	createdAt := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	put(t, filepath.Join(store, "snapshots", "base", "snapshot.json"), engine.SnapshotMeta{
		Name:      "base",
		CreatedAt: createdAt,
		DiskBytes: 5000,
	})
	put(t, filepath.Join(store, "forks", "agent", "fork.json"), engine.ForkMeta{
		Name:              "agent",
		Snapshot:          "base",
		SnapshotCreatedAt: createdAt,
		Method:            clone.Copy,
		Pooled:            true,
		DiskBytes:         2000,
		InitialDiskBytes:  1500,
		DeltaBytes:        500,
	})
	runRes := engine.RunResult{
		Fork:      "agent",
		Run:       1,
		Scenario:  "default",
		OK:        true,
		StartedAt: time.Now().UTC(),
		Cost: &engine.RunCost{
			CloneMethod:     clone.Copy,
			Pooled:          true,
			DiskBeforeBytes: 1500,
			DiskAfterBytes:  2000,
			DiskDeltaBytes:  500,
			PeakDiskBytes:   2200,
			Timings:         engine.RunTimings{WaitMS: 7, ScenarioMS: 12},
		},
	}
	put(t, filepath.Join(store, "forks", "agent", "runs", "0001", "run.json"), runRes)
	tag := createdAt.UTC().Format("20060102T150405.000000000Z")
	oldTag := createdAt.Add(-time.Hour).UTC().Format("20060102T150405.000000000Z")
	put(t, filepath.Join(store, "forks", ".pool", "base", "ready-"+tag+"-copy-aa11", ".pool.json"), map[string]any{"disk_bytes": 1500})
	put(t, filepath.Join(store, "forks", ".pool", "base", "ready-"+tag+"-copy-bb22", ".pool.json"), map[string]any{"disk_bytes": 1500})
	put(t, filepath.Join(store, "forks", ".pool", "base", "ready-"+oldTag+"-copy-cc33", ".pool.json"), map[string]any{"disk_bytes": 1000})
	put(t, filepath.Join(store, "history", "comparisons", "comp1.json"), engine.ComparisonHistory{
		SchemaVersion: 1,
		CreatedAt:     time.Now().UTC(),
		A:             "agent",
		B:             "other",
		Equal:         true,
		Changes:       map[string]int{"database": 0, "calls": 0, "emails": 0, "responses": 0, "blocked": 0, "setup": 0},
		Cost:          &diff.ReportCost{TotalDiskBytes: 4000, PeakDiskBytes: 4200},
	})

	s := collect([]string{root}, "")
	if len(s.Stores) != 1 || s.Stores[0].PoolReady != 2 || s.Stores[0].DiskBytes != 11000 {
		t.Fatalf("Stores = %+v, want PoolReady=2 DiskBytes=11000", s.Stores)
	}
	if len(s.Runs) != 1 || s.Runs[0].Cost == nil || !s.Runs[0].Cost.Pooled || s.Runs[0].Cost.Timings.WaitMS != 7 {
		t.Fatalf("Runs = %+v", s.Runs)
	}
	if len(s.Comparisons) != 1 || s.Comparisons[0].Cost == nil || s.Comparisons[0].Cost.TotalDiskBytes != 4000 {
		t.Fatalf("Comparisons = %+v", s.Comparisons)
	}

	h := handler(Options{Roots: []string{root}}, "127.0.0.1:7845")
	for _, tc := range []struct {
		url, want string
	}{
		{"/api/state", `"pool_ready":2`},
		{"/api/run?id=" + s.Runs[0].ID, `"peak_disk_bytes":2200`},
		{"/api/comparison?id=" + s.Comparisons[0].ID, `"total_disk_bytes":4000`},
	} {
		req := httptest.NewRequest("GET", tc.url, nil)
		req.Host = "127.0.0.1:7845"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var js bytes.Buffer
		_ = json.Compact(&js, w.Body.Bytes())
		if w.Code != 200 || !strings.Contains(js.String(), tc.want) {
			t.Fatalf("%s: code=%d body=%s (want %s)", tc.url, w.Code, js.String(), tc.want)
		}
	}
}

func TestDashboardPoolReadyZeroWhenSnapshotStaleAndSkipsCorruptEntry(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "proj")
	store := filepath.Join(proj, ".doppel")
	if err := os.MkdirAll(store, 0755); err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(proj, "seed.sql")
	if err := os.WriteFile(seed, []byte("SELECT 1;\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(proj, "doppel.json")
	cfgRaw := `{"name":"proj","state":{"type":"sqlite"},"snapshot":{"inputs":["seed.sql"]},"app":{"command":["unused"]},"scenarios":{"default":{"command":["unused"]}}}`
	if err := os.WriteFile(cfgPath, []byte(cfgRaw), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	fp, _, err := inputs.Compute(cfg, store)
	if err != nil {
		t.Fatal(err)
	}
	createdAt := time.Now().UTC()
	put(t, filepath.Join(store, "snapshots", "base", "snapshot.json"), engine.SnapshotMeta{
		Name:      "base",
		State:     config.State{Type: "sqlite"},
		CreatedAt: createdAt,
		Inputs:    fp,
		DiskBytes: 2048,
	})
	tag := createdAt.UTC().Format("20060102T150405.000000000Z")
	put(t, filepath.Join(store, "forks", ".pool", "base", "ready-"+tag+"-copy-aa11", ".pool.json"), map[string]any{"disk_bytes": 1500})
	corruptEntry := filepath.Join(store, "forks", ".pool", "base", "ready-"+tag+"-copy-bad0")
	if err := os.MkdirAll(filepath.Join(corruptEntry, "state"), 0755); err != nil {
		t.Fatal(err)
	}

	s := collect([]string{root}, "")
	if len(s.Stores) != 1 || s.Stores[0].PoolReady != 1 {
		t.Fatalf("Stores fresh = %+v, want PoolReady=1 (skipping corrupt entry)", s.Stores)
	}

	if err := os.WriteFile(seed, []byte("SELECT 2;\n"), 0644); err != nil {
		t.Fatal(err)
	}
	s = collect([]string{root}, "")
	if len(s.Stores) != 1 || s.Stores[0].PoolReady != 0 {
		t.Fatalf("Stores stale = %+v, want PoolReady=0 after tracked seed change", s.Stores)
	}
}

func TestDashboardPoolReadyZeroWhenStaleCustomStoreAndConfig(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "app")
	store := filepath.Join(root, "shared")
	if err := os.MkdirAll(proj, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(store, 0755); err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(proj, "seed.sql")
	if err := os.WriteFile(seed, []byte("SELECT 1;\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(proj, "doppel.custom.json")
	cfgRaw := `{"name":"proj","state":{"type":"sqlite"},"snapshot":{"inputs":["seed.sql"]},"app":{"command":["unused"]},"scenarios":{"default":{"command":["unused"]}}}`
	if err := os.WriteFile(cfgPath, []byte(cfgRaw), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	fp, _, err := inputs.Compute(cfg, store)
	if err != nil {
		t.Fatal(err)
	}
	createdAt := time.Now().UTC()
	put(t, filepath.Join(store, "snapshots", "base", "snapshot.json"), engine.SnapshotMeta{
		Name:      "base",
		State:     config.State{Type: "sqlite"},
		CreatedAt: createdAt,
		Inputs:    fp,
		DiskBytes: 2048,
	})
	tag := createdAt.UTC().Format("20060102T150405.000000000Z")
	put(t, filepath.Join(store, "forks", ".pool", "base", "ready-"+tag+"-copy-aa11", ".pool.json"), map[string]any{
		"disk_bytes":  1500,
		"config_path": cfgPath,
	})

	s := collect([]string{root}, "")
	if len(s.Stores) != 1 || s.Stores[0].PoolReady != 1 {
		t.Fatalf("Stores custom fresh = %+v, want PoolReady=1", s.Stores)
	}

	if err := os.WriteFile(seed, []byte("SELECT 2;\n"), 0644); err != nil {
		t.Fatal(err)
	}
	s = collect([]string{root}, "")
	if len(s.Stores) != 1 || s.Stores[0].PoolReady != 0 {
		t.Fatalf("Stores custom stale = %+v, want PoolReady=0 after tracked seed change", s.Stores)
	}
}

func TestDashboardComputesDiskBytesForLegacyMetadata(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, "legacy", ".doppel")
	put(t, filepath.Join(store, "snapshots", "base", "snapshot.json"), engine.SnapshotMeta{
		Name:      "base",
		CreatedAt: time.Now().UTC(),
	})
	if err := os.MkdirAll(filepath.Join(store, "snapshots", "base", "state"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "snapshots", "base", "state", "app.db"), make([]byte, 2048), 0644); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(store, "forks", "f1", "fork.json"), engine.ForkMeta{
		Name:      "f1",
		Snapshot:  "base",
		CreatedAt: time.Now().UTC(),
	})
	if err := os.MkdirAll(filepath.Join(store, "forks", "f1", "state"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "forks", "f1", "state", "app.db"), make([]byte, 4096), 0644); err != nil {
		t.Fatal(err)
	}

	s := collect([]string{root}, "")
	if len(s.Stores) != 1 || s.Stores[0].DiskBytes < 6144 {
		t.Fatalf("Stores legacy DiskBytes = %+v, want >= 6144", s.Stores)
	}
	if len(s.Forks) != 1 || s.Forks[0].DiskBytes < 4096 {
		t.Fatalf("Forks legacy DiskBytes = %+v, want >= 4096", s.Forks)
	}
}

func TestDashboardCaseOnlyPoolDirMatchesSnapshot(t *testing.T) {
	root := t.TempDir()
	probe := filepath.Join(root, "caseProbeA")
	if err := os.WriteFile(probe, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	infoA, errA := os.Stat(probe)
	infoB, errB := os.Stat(filepath.Join(root, "caseprobea"))
	if errA != nil || errB != nil || !os.SameFile(infoA, infoB) {
		t.Skip("filesystem is case-sensitive")
	}
	store := filepath.Join(root, "app", ".doppel")
	createdAt := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	put(t, filepath.Join(store, "snapshots", "base", "snapshot.json"), engine.SnapshotMeta{
		Name:      "base",
		CreatedAt: createdAt,
		DiskBytes: 1024,
	})
	tag := createdAt.UTC().Format("20060102T150405.000000000Z")
	put(t, filepath.Join(store, "forks", ".pool", "Base", "ready-"+tag+"-copy-aa11", ".pool.json"), map[string]any{
		"disk_bytes": 512,
	})
	s := collect([]string{root}, "")
	if len(s.Stores) != 1 || s.Stores[0].PoolReady != 1 {
		t.Fatalf("Stores = %+v, want PoolReady=1 for mismatched case dir on case-insensitive FS", s.Stores)
	}
}

func TestDashboardLegacyDiskWalkDoesNotHideExistingRecords(t *testing.T) {
	orig := scanMaxEntries
	scanMaxEntries = 80
	t.Cleanup(func() { scanMaxEntries = orig })

	root := t.TempDir()
	store := filepath.Join(root, "legacy", ".doppel")
	now := time.Now().UTC()
	put(t, filepath.Join(store, "snapshots", "base", "snapshot.json"), engine.SnapshotMeta{
		Name:      "base",
		CreatedAt: now,
	})
	for d := range 10 {
		for f := range 10 {
			p := filepath.Join(store, "snapshots", "base", "blobs", fmt.Sprintf("d%02d", d), fmt.Sprintf("f%02d.bin", f))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	put(t, filepath.Join(store, "forks", "agent", "fork.json"), engine.ForkMeta{
		Name:      "agent",
		Snapshot:  "base",
		CreatedAt: now,
		DiskBytes: 512,
	})
	put(t, filepath.Join(store, "history", "runs", "r1.json"), engine.RunHistory{
		SchemaVersion: engine.HistoryVersion,
		RunResult:     engine.RunResult{Fork: "agent", Run: 1, OK: true, StartedAt: now, DurationMS: 10},
	})
	put(t, filepath.Join(store, "history", "comparisons", "c1.json"), engine.ComparisonHistory{
		SchemaVersion: engine.HistoryVersion,
		A:             "main",
		B:             "agent",
		Equal:         true,
		CreatedAt:     now,
		DurationMS:    5,
		Changes:       map[string]int{"database": 0, "calls": 0, "emails": 0, "responses": 0, "blocked": 0, "setup": 0},
	})

	s := collect([]string{root}, "")
	if len(s.Stores) != 1 || len(s.Forks) != 1 || len(s.Runs) != 1 || len(s.Comparisons) != 1 {
		t.Fatalf("legacy disk walk hid records: stores=%d forks=%d runs=%d comparisons=%d warnings=%v", len(s.Stores), len(s.Forks), len(s.Runs), len(s.Comparisons), s.Warnings)
	}
	if !strings.Contains(strings.Join(s.Warnings, "\n"), "entry limit reached") {
		t.Fatalf("Warnings = %v, want entry limit reached", s.Warnings)
	}
}

func TestDashboardPoolReadinessRespectsBudgetAndCachesAcrossRequests(t *testing.T) {
	t.Run("oversized_seed_warns_without_hiding_records", func(t *testing.T) {
		root := t.TempDir()
		proj := filepath.Join(root, "proj")
		store := filepath.Join(proj, ".doppel")
		seed := filepath.Join(proj, "seed.bin")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(seed, make([]byte, 5<<20), 0o644); err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(proj, "doppel.json")
		cfgRaw := `{"name":"bigseed","state":{"type":"sqlite"},"snapshot":{"inputs":["seed.bin"]},"app":{"command":["unused"]},"scenarios":{"default":{"command":["unused"]}}}`
		if err := os.WriteFile(cfgPath, []byte(cfgRaw), 0o644); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		put(t, filepath.Join(store, "snapshots", "base", "snapshot.json"), engine.SnapshotMeta{
			Name:      "base",
			CreatedAt: now,
			DiskBytes: 1024,
			Inputs:    &inputs.Fingerprint{Version: inputs.Version, Config: map[string]string{}, Files: map[string]string{"seed.bin": "abc"}},
		})
		tag := now.Format("20060102T150405.000000000Z")
		put(t, filepath.Join(store, "forks", ".pool", "base", "ready-"+tag+"-copy-aa11", ".pool.json"), map[string]any{
			"disk_bytes":  512,
			"config_path": cfgPath,
		})
		put(t, filepath.Join(store, "history", "runs", "r1.json"), engine.RunHistory{
			SchemaVersion: engine.HistoryVersion,
			RunResult:     engine.RunResult{Fork: "agent", Run: 1, OK: true, StartedAt: now, DurationMS: 10},
		})
		put(t, filepath.Join(store, "history", "comparisons", "c1.json"), engine.ComparisonHistory{
			SchemaVersion: engine.HistoryVersion,
			A:             "main",
			B:             "agent",
			Equal:         true,
			CreatedAt:     now,
			DurationMS:    5,
			Changes:       map[string]int{"database": 0, "calls": 0, "emails": 0, "responses": 0, "blocked": 0, "setup": 0},
		})

		req := httptest.NewRequest("GET", "/api/state", nil)
		req.Host = "127.0.0.1:7845"
		w := httptest.NewRecorder()
		handlerWithCache(Options{Roots: []string{root}}, "127.0.0.1:7845", newFingerprintCache()).ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("status = %d: %s", w.Code, w.Body.String())
		}
		var got State
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Runs) != 1 || len(got.Comparisons) != 1 {
			t.Fatalf("records hidden: runs=%d comparisons=%d", len(got.Runs), len(got.Comparisons))
		}
		if !strings.Contains(strings.Join(got.Warnings, "\n"), inputs.ErrBudgetExceeded.Error()) {
			t.Fatalf("Warnings = %v, want %v", got.Warnings, inputs.ErrBudgetExceeded)
		}
	})

	t.Run("caches_unchanged_inputs_and_invalidates_on_change", func(t *testing.T) {
		root := t.TempDir()
		proj := filepath.Join(root, "proj")
		store := filepath.Join(proj, ".doppel")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		seed := filepath.Join(proj, "seed.js")
		if err := os.WriteFile(seed, []byte("console.log(1);\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(proj, "doppel.json")
		cfgRaw := `{"name":"cached","state":{"type":"sqlite"},"snapshot":{"inputs":["seed.js"]},"app":{"command":["unused"]},"scenarios":{"default":{"command":["unused"]}}}`
		if err := os.WriteFile(cfgPath, []byte(cfgRaw), 0o644); err != nil {
			t.Fatal(err)
		}
		past := time.Now().Add(-10 * time.Second)
		for _, p := range []string{seed, cfgPath, proj} {
			if err := os.Chtimes(p, past, past); err != nil {
				t.Fatal(err)
			}
		}
		cfg, err := config.Load(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		fp, _, err := inputs.Compute(cfg, store)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		put(t, filepath.Join(store, "snapshots", "base", "snapshot.json"), engine.SnapshotMeta{
			Name:      "base",
			CreatedAt: now,
			DiskBytes: 1024,
			Inputs:    fp,
		})
		tag := now.Format("20060102T150405.000000000Z")
		put(t, filepath.Join(store, "forks", ".pool", "base", "ready-"+tag+"-copy-aa11", ".pool.json"), map[string]any{
			"disk_bytes":  512,
			"config_path": cfgPath,
		})
		for _, p := range []string{seed, cfgPath, proj} {
			if err := os.Chtimes(p, past, past); err != nil {
				t.Fatal(err)
			}
		}

		cache := newFingerprintCache()
		h := handlerWithCache(Options{Roots: []string{root}}, "127.0.0.1:7845", cache)
		callState := func() State {
			req := httptest.NewRequest("GET", "/api/state", nil)
			req.Host = "127.0.0.1:7845"
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != 200 {
				t.Fatalf("status = %d: %s", w.Code, w.Body.String())
			}
			var s State
			if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
				t.Fatal(err)
			}
			return s
		}

		s1 := callState()
		if len(s1.Stores) != 1 || s1.Stores[0].PoolReady != 1 {
			t.Fatalf("first call Stores = %+v, want PoolReady=1", s1.Stores)
		}
		s2 := callState()
		if len(s2.Stores) != 1 || s2.Stores[0].PoolReady != 1 {
			t.Fatalf("second call Stores = %+v, want PoolReady=1", s2.Stores)
		}
		if cache.misses != 1 || cache.hits != 1 {
			t.Fatalf("cache stats after two clean calls = (hits=%d, misses=%d), want (1, 1)", cache.hits, cache.misses)
		}

		if err := os.WriteFile(seed, []byte("console.log(2);\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		s3 := callState()
		if len(s3.Stores) != 1 || s3.Stores[0].PoolReady != 0 {
			t.Fatalf("third call Stores = %+v, want PoolReady=0 after seed modification", s3.Stores)
		}
		if cache.misses != 2 {
			t.Fatalf("cache misses after seed change = %d, want 2", cache.misses)
		}
	})
}

func TestDashboardCacheInvalidatesOnProbeTargetAppearance(t *testing.T) {
	t.Run("probe_invalidation", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "generated", "seed.sql")
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := filepath.Join(dir, "doppel.json")
		if err := os.WriteFile(cfg, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		past := time.Now().Add(-10 * time.Second)
		for _, p := range []string{cfg, filepath.Dir(target), dir} {
			if err := os.Chtimes(p, past, past); err != nil {
				t.Fatal(err)
			}
		}
		cfgStat, err := statPath(cfg)
		if err != nil {
			t.Fatal(err)
		}
		probeStat, err := statPath(target)
		if err != nil {
			t.Fatal(err)
		}
		entry := cachedFingerprint{
			cfg:       cfgStat,
			probes:    []pathStat{probeStat},
			fp:        &inputs.Fingerprint{Version: inputs.Version},
			checkedAt: time.Now(),
		}
		if ok, _ := entry.valid(nil, 0, 0); !ok {
			t.Fatal("entry should be valid before target creation")
		}
		if err := os.WriteFile(target, []byte("SELECT 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if ok, _ := entry.valid(nil, 0, 0); ok {
			t.Fatal("entry stayed valid after probe target creation")
		}
	})

	t.Run("dangling_symlink_input", func(t *testing.T) {
		root := t.TempDir()
		proj := filepath.Join(root, "proj")
		store := filepath.Join(proj, ".doppel")
		genDir := filepath.Join(proj, "generated")
		if err := os.MkdirAll(genDir, 0o755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(genDir, "seed.sql")
		link := filepath.Join(proj, "seed.sql")
		symlink.Make(t, target, link)
		cfgPath := filepath.Join(proj, "doppel.json")
		cfgRaw := `{"name":"symcache","state":{"type":"sqlite"},"snapshot":{"inputs":["seed.sql"]},"app":{"command":["unused"]},"scenarios":{"default":{"command":["unused"]}}}`
		if err := os.WriteFile(cfgPath, []byte(cfgRaw), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		fp, _, err := inputs.Compute(cfg, store)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		put(t, filepath.Join(store, "snapshots", "base", "snapshot.json"), engine.SnapshotMeta{
			Name:      "base",
			CreatedAt: now,
			DiskBytes: 1024,
			Inputs:    fp,
		})
		tag := now.Format("20060102T150405.000000000Z")
		put(t, filepath.Join(store, "forks", ".pool", "base", "ready-"+tag+"-copy-aa11", ".pool.json"), map[string]any{
			"disk_bytes":  512,
			"config_path": cfgPath,
		})
		past := time.Now().Add(-10 * time.Second)
		for _, p := range []string{cfgPath, genDir, proj} {
			if err := os.Chtimes(p, past, past); err != nil {
				t.Fatal(err)
			}
		}

		cache := newFingerprintCache()
		h := handlerWithCache(Options{Roots: []string{root}}, "127.0.0.1:7845", cache)
		callState := func() State {
			req := httptest.NewRequest("GET", "/api/state", nil)
			req.Host = "127.0.0.1:7845"
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != 200 {
				t.Fatalf("status = %d: %s", w.Code, w.Body.String())
			}
			var s State
			if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
				t.Fatal(err)
			}
			return s
		}

		s1 := callState()
		if len(s1.Stores) != 1 || s1.Stores[0].PoolReady != 1 {
			t.Fatalf("first call Stores = %+v, want PoolReady=1", s1.Stores)
		}
		s2 := callState()
		if len(s2.Stores) != 1 || s2.Stores[0].PoolReady != 1 {
			t.Fatalf("second call Stores = %+v, want PoolReady=1", s2.Stores)
		}
		if cache.misses != 1 || cache.hits != 1 {
			t.Fatalf("cache stats after two clean calls = (hits=%d, misses=%d), want (1, 1)", cache.hits, cache.misses)
		}
		if err := os.WriteFile(target, []byte("SELECT 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		s3 := callState()
		if len(s3.Stores) != 1 || s3.Stores[0].PoolReady != 0 {
			t.Fatalf("third call Stores = %+v, want PoolReady=0 after symlink target creation", s3.Stores)
		}
		if cache.misses != 2 {
			t.Fatalf("cache misses after symlink target creation = %d, want 2", cache.misses)
		}
	})
}

func TestDashboardCacheChargesBudgetTracksPermissionsAndRetriesWhenBudgetGrows(t *testing.T) {
	t.Run("validation_charges_budget", func(t *testing.T) {
		dir := t.TempDir()
		cfg := filepath.Join(dir, "doppel.json")
		if err := os.WriteFile(cfg, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		var filePaths []string
		for i := range 3 {
			p := filepath.Join(dir, fmt.Sprintf("f%d.txt", i))
			if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			filePaths = append(filePaths, p)
		}
		past := time.Now().Add(-10 * time.Second)
		for _, p := range append([]string{cfg}, filePaths...) {
			if err := os.Chtimes(p, past, past); err != nil {
				t.Fatal(err)
			}
		}
		cfgStat, err := statPath(cfg)
		if err != nil {
			t.Fatal(err)
		}
		entry := cachedFingerprint{
			cfg:       cfgStat,
			files:     statPaths(filePaths),
			fp:        &inputs.Fingerprint{Version: inputs.Version},
			checkedAt: time.Now(),
		}
		budget := 2
		ok, err := entry.valid(&budget, budget, scanMaxBytes)
		if ok || !errors.Is(err, inputs.ErrBudgetExceeded) || budget != 0 {
			t.Fatalf("valid(budget=2) = (%v, %v, rem=%d), want (false, ErrBudgetExceeded, 0)", ok, err, budget)
		}
		fullBudget := 10
		ok, err = entry.valid(&fullBudget, fullBudget, scanMaxBytes)
		if !ok || err != nil || fullBudget != 6 {
			t.Fatalf("valid(budget=10) = (%v, %v, rem=%d), want (true, nil, 6)", ok, err, fullBudget)
		}
	})

	t.Run("permission_change_invalidates", func(t *testing.T) {
		dir := t.TempDir()
		cfg := filepath.Join(dir, "doppel.json")
		seed := filepath.Join(dir, "seed.sql")
		if err := os.WriteFile(cfg, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(seed, []byte("SELECT 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(seed, 0o644) })
		past := time.Now().Add(-10 * time.Second)
		for _, p := range []string{cfg, seed} {
			if err := os.Chtimes(p, past, past); err != nil {
				t.Fatal(err)
			}
		}
		cfgStat, err := statPath(cfg)
		if err != nil {
			t.Fatal(err)
		}
		seedStat, err := statPath(seed)
		if err != nil {
			t.Fatal(err)
		}
		entry := cachedFingerprint{
			cfg:       cfgStat,
			files:     []pathStat{seedStat},
			fp:        &inputs.Fingerprint{Version: inputs.Version},
			checkedAt: time.Now(),
		}
		if ok, err := entry.valid(nil, 0, 0); !ok || err != nil {
			t.Fatalf("valid before chmod = (%v, %v), want (true, nil)", ok, err)
		}
		if err := os.Chmod(seed, 0o444); err != nil {
			t.Fatal(err)
		}
		if ok, err := entry.valid(nil, 0, 0); ok || err != nil {
			t.Fatalf("valid after chmod 0444 = (%v, %v), want (false, nil)", ok, err)
		}
	})

	t.Run("retries_budget_error_when_more_budget_available", func(t *testing.T) {
		proj := t.TempDir()
		store := filepath.Join(proj, ".doppel")
		if err := os.MkdirAll(store, 0o755); err != nil {
			t.Fatal(err)
		}
		seed := filepath.Join(proj, "seed.bin")
		if err := os.WriteFile(seed, make([]byte, 100<<10), 0o644); err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(proj, "doppel.json")
		cfgRaw := `{"name":"retrybudget","state":{"type":"sqlite"},"snapshot":{"inputs":["seed.bin"]},"app":{"command":["unused"]},"scenarios":{"default":{"command":["unused"]}}}`
		if err := os.WriteFile(cfgPath, []byte(cfgRaw), 0o644); err != nil {
			t.Fatal(err)
		}
		past := time.Now().Add(-10 * time.Second)
		for _, p := range []string{seed, cfgPath, proj} {
			if err := os.Chtimes(p, past, past); err != nil {
				t.Fatal(err)
			}
		}

		cache := newFingerprintCache()
		e1, b1 := scanMaxEntries, int64(10<<10)
		if _, err := cache.get(cfgPath, store, &e1, &b1); !errors.Is(err, inputs.ErrBudgetExceeded) {
			t.Fatalf("small budget err = %v, want ErrBudgetExceeded", err)
		}
		e2, b2 := scanMaxEntries, int64(10<<10)
		if _, err := cache.get(cfgPath, store, &e2, &b2); !errors.Is(err, inputs.ErrBudgetExceeded) {
			t.Fatalf("repeated small budget err = %v, want ErrBudgetExceeded", err)
		}
		if cache.misses != 1 || cache.hits != 1 {
			t.Fatalf("cache stats on repeated tight budget = (hits=%d, misses=%d), want (1, 1)", cache.hits, cache.misses)
		}
		e3, b3 := scanMaxEntries, int64(1<<20)
		fp, err := cache.get(cfgPath, store, &e3, &b3)
		if err != nil || fp == nil {
			t.Fatalf("larger budget call = (%v, %v), want success", fp, err)
		}
		if cache.misses != 2 {
			t.Fatalf("cache misses after budget increase = %d, want 2", cache.misses)
		}
	})
}

func TestDashboard404AndLogTruncation(t *testing.T) {
	root, store, r := fixture(t)
	runDir := filepath.Join(store, "forks", "agent", "runs", "0001")
	put(t, filepath.Join(runDir, "run.json"), r)
	oversized := strings.Repeat("a", (64<<10)+100)
	if err := os.WriteFile(filepath.Join(runDir, "app.log"), []byte(oversized), 0o600); err != nil {
		t.Fatal(err)
	}

	h := handler(Options{Roots: []string{root}}, "127.0.0.1:7845")
	req404 := httptest.NewRequest("GET", "/api/run?id=missing", nil)
	req404.Host = "127.0.0.1:7845"
	w404 := httptest.NewRecorder()
	h.ServeHTTP(w404, req404)
	var errBody struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w404.Body.Bytes(), &errBody); err != nil || w404.Code != 404 || errBody.Error.Code != "Not Found" {
		t.Fatalf("404 payload: %d %s (%v)", w404.Code, w404.Body.String(), err)
	}

	s := collect([]string{root}, "")
	reqRun := httptest.NewRequest("GET", "/api/run?id="+s.Runs[0].ID, nil)
	reqRun.Host = "127.0.0.1:7845"
	wRun := httptest.NewRecorder()
	h.ServeHTTP(wRun, reqRun)
	var detail runDetail
	if err := json.Unmarshal(wRun.Body.Bytes(), &detail); err != nil || wRun.Code != 200 {
		t.Fatalf("run detail: %d %v", wRun.Code, err)
	}
	if !strings.HasPrefix(detail.Logs["app"], "[last 64 KiB]\n") {
		t.Fatalf("expected 64 KiB truncation prefix, got %q", detail.Logs["app"][:min(40, len(detail.Logs["app"]))])
	}
}
