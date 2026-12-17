package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
	"github.com/LynnfiniteOrg/doppel/internal/dashboard"
	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
)

func TestConcurrencyLimitCapsConcurrentRuns(t *testing.T) {
	t.Parallel()
	e := newEnv(t, backends[0])
	probeLog := filepath.Join(t.TempDir(), "probe.log")
	probeScript := `import fs from "node:fs";
const log = process.env.PROBE_LOG_FILE;
const id = process.env.DOPPEL_FORK;
fs.appendFileSync(log, id + ":enter\n");
await new Promise(r => setTimeout(r, 200));
fs.appendFileSync(log, id + ":leave\n");
`
	if err := os.WriteFile(filepath.Join(e.app, "probe.mjs"), []byte(probeScript), 0o644); err != nil {
		t.Fatal(err)
	}
	editCheckConfig(t, e.app, backends[0].config, func(cfg map[string]any) {
		cfg["limits"] = map[string]any{"max_concurrent_runs": 1}
		cfg["scenarios"] = map[string]any{
			"default": map[string]any{"command": []string{"node", "probe.mjs"}},
		}
	})

	e.snapshot("base")
	forks := []string{
		e.fork("base", "c1").Name,
		e.fork("base", "c2").Name,
		e.fork("base", "c3").Name,
	}

	results := make([]engine.RunResult, len(forks))
	errs := make([]error, len(forks))
	var wg sync.WaitGroup
	for i, fork := range forks {
		wg.Go(func() {
			cmd := exec.Command(bin, "run", fork, "--json", "--config", filepath.Join(e.app, backends[0].config), "--store", e.store)
			cmd.Env = append(os.Environ(), "PROBE_LOG_FILE="+probeLog)
			out, err := cmd.CombinedOutput()
			if err != nil {
				errs[i] = fmt.Errorf("run %s: %v: %s", fork, err, out)
				return
			}
			if uerr := json.Unmarshal(out, &results[i]); uerr != nil {
				errs[i] = fmt.Errorf("unmarshal %s: %v: %s", fork, uerr, out)
			}
		})
	}
	wg.Wait()

	var waited int
	for i := range forks {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if !results[i].OK || results[i].Cost == nil {
			t.Fatalf("run %d missing OK/Cost: %+v", i, results[i])
		}
		if results[i].Cost.Timings.WaitMS > 0 {
			waited++
		}
	}
	if waited == 0 {
		t.Fatalf("expected queued runs to record positive wait_ms: %+v", results)
	}
	raw, err := os.ReadFile(probeLog)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(raw))
	if len(lines) != 6 {
		t.Fatalf("probe lines = %q, want 6", lines)
	}
	active := 0
	for _, line := range lines {
		_, ev, _ := strings.Cut(line, ":")
		switch ev {
		case "enter":
			active++
			if active > 1 {
				t.Fatalf("concurrent runs exceeded cap=1: %q", lines)
			}
		case "leave":
			active--
		default:
			t.Fatalf("unexpected probe event %q", line)
		}
	}

	probeLog2 := filepath.Join(t.TempDir(), "probe2.log")
	f4 := e.fork("base", "c4").Name
	f5 := e.fork("base", "c5").Name
	var wg2 sync.WaitGroup
	errs2 := make([]error, 2)
	for i, fork := range []string{f4, f5} {
		wg2.Go(func() {
			cmd := exec.Command(bin, "run", fork, "--max-concurrent-runs", "1", "--json", "--config", filepath.Join(e.app, backends[0].config), "--store", e.store)
			cmd.Env = append(os.Environ(), "PROBE_LOG_FILE="+probeLog2)
			if out, err := cmd.CombinedOutput(); err != nil {
				errs2[i] = fmt.Errorf("run %s: %v: %s", fork, err, out)
			}
		})
	}
	wg2.Wait()
	for i := range errs2 {
		if errs2[i] != nil {
			t.Fatal(errs2[i])
		}
	}
	raw2, err := os.ReadFile(probeLog2)
	if err != nil {
		t.Fatal(err)
	}
	lines2 := strings.Fields(string(raw2))
	if len(lines2) != 4 {
		t.Fatalf("probe2 lines = %q, want 4", lines2)
	}
	active2 := 0
	for _, line := range lines2 {
		_, ev, _ := strings.Cut(line, ":")
		if ev == "enter" {
			active2++
			if active2 > 1 {
				t.Fatalf("concurrent CLI flag runs exceeded cap=1: %q", lines2)
			}
		} else if ev == "leave" {
			active2--
		}
	}
}

func TestForkPoolWarmClaimAndInvalidate(t *testing.T) {
	t.Parallel()
	e := newEnv(t, backends[0])
	e.snapshot("base")

	var warm engine.PoolWarmResult
	e.ok(&warm, "pool", "warm", "--size", "2")
	if warm.Ready != 2 || warm.Created != 2 || warm.Target != 2 || warm.DiskBytes == 0 {
		t.Fatalf("pool warm = %+v", warm)
	}

	var status struct {
		Pool []engine.PoolStatus `json:"pool"`
	}
	e.ok(&status, "pool", "status")
	if len(status.Pool) != 1 || status.Pool[0].Ready != 2 || status.Pool[0].StaleEntries != 0 {
		t.Fatalf("pool status = %+v", status)
	}

	out, code := e.doppel("check", "--code", appCopy(t, "", "", ""))
	if code != 0 {
		t.Fatalf("check failed (exit %d): %s", code, out)
	}
	var chk engine.CheckResult
	if err := json.Unmarshal(out, &chk); err != nil {
		t.Fatal(err)
	}
	if chk.Changed || chk.Cost == nil || chk.Cost.ForksCreated != 2 || chk.Cost.PooledForks != 2 {
		t.Fatalf("pooled check result = %+v", chk)
	}

	e.ok(&warm, "pool", "warm", "--size", "2")
	if warm.Ready != 2 {
		t.Fatalf("rewarm = %+v", warm)
	}

	editSeed(t, e, "await db.close();", "// touched seed\nawait db.close();")
	e.ok(&status, "pool", "status")
	if len(status.Pool) != 1 || status.Pool[0].Stale != inputs.Stale || status.Pool[0].Ready != 0 || status.Pool[0].StaleEntries != 2 {
		t.Fatalf("stale pool status = %+v", status)
	}

	e.expectError(string(engine.ErrSnapshotStale), "pool", "warm", "--size", "2")
	e.ok(&status, "pool", "status")
	if status.Pool[0].StaleEntries != 0 {
		t.Fatalf("stale entries remained after failed warm: %+v", status)
	}

	out, code = e.doppel("check", "--code", appCopy(t, "", "", ""))
	if code != 0 {
		t.Fatalf("check after stale seed failed (exit %d): %s", code, out)
	}
	var rebuilt engine.CheckResult
	if err := json.Unmarshal(out, &rebuilt); err != nil {
		t.Fatal(err)
	}
	if rebuilt.Changed || !rebuilt.SnapshotBuilt {
		t.Fatalf("expected clean snapshot rebuild: %+v", rebuilt)
	}

	var cleared engine.PoolClearResult
	e.ok(&cleared, "pool", "clear")
	if cleared.Removed != 0 {
		t.Fatalf("pool clear after empty pool = %+v", cleared)
	}
}

func TestResourceCostAccountingAndDashboard(t *testing.T) {
	t.Parallel()
	e := newEnv(t, backends[0])

	var snap engine.SnapshotMeta
	e.ok(&snap, "snapshot", "base")
	if snap.DiskBytes <= 0 {
		t.Fatalf("snapshot disk_bytes = %d, want > 0", snap.DiskBytes)
	}

	e.ok(nil, "pool", "warm", "--size", "3")

	var fa, fb engine.ForkMeta
	e.ok(&fa, "fork", "base", "fa")
	e.ok(&fb, "fork", "base", "fb")
	if !fa.Pooled || !fb.Pooled || fa.DiskBytes <= 0 || fb.DiskBytes <= 0 {
		t.Fatalf("fork metas = (%+v, %+v)", fa, fb)
	}

	var ra, rb engine.RunResult
	e.ok(&ra, "run", fa.Name)
	e.ok(&rb, "run", fb.Name)
	for _, r := range []engine.RunResult{ra, rb} {
		if !r.OK || r.Cost == nil || !r.Cost.Pooled || r.Cost.DiskBeforeBytes <= 0 || r.Cost.DiskAfterBytes < r.Cost.DiskBeforeBytes || r.Cost.PeakDiskBytes < r.Cost.DiskAfterBytes {
			t.Fatalf("run cost = %+v", r)
		}
	}

	var rep diff.Report
	e.ok(&rep, "diff", fa.Name, fb.Name)
	if !rep.Equal || rep.Cost == nil || rep.Cost.A == nil || !rep.Cost.A.Pooled || rep.Cost.B == nil || !rep.Cost.B.Pooled || rep.Cost.TotalDiskBytes <= 0 || rep.Cost.PeakDiskBytes < rep.Cost.TotalDiskBytes {
		t.Fatalf("diff cost = %+v", rep.Cost)
	}

	var listing engine.Listing
	e.ok(&listing, "list")
	if len(listing.Snapshots) != 1 || listing.Snapshots[0].DiskBytes <= 0 || len(listing.Pool) != 1 || listing.Pool[0].Ready != 1 {
		t.Fatalf("listing = %+v", listing)
	}

	out, code := e.doppel("check", "--code", appCopy(t, "", "", ""))
	if code != 0 {
		t.Fatalf("check failed (exit %d): %s", code, out)
	}
	var chk engine.CheckResult
	if err := json.Unmarshal(out, &chk); err != nil {
		t.Fatal(err)
	}
	if chk.Cost == nil || chk.Cost.ForksCreated != 2 || chk.Cost.PooledForks != 1 || chk.Cost.TotalDiskBytes <= 0 || chk.Cost.PeakDiskBytes <= 0 {
		t.Fatalf("check cost = %+v", chk.Cost)
	}
	e.ok(nil, "pool", "warm", "--size", "1")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	urlCh := make(chan string, 1)
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- dashboard.Serve(ctx, dashboard.Options{Listen: "127.0.0.1:0", Store: e.store}, func(s dashboard.Startup) error {
			urlCh <- s.URL
			return nil
		})
	}()
	var baseURL string
	select {
	case baseURL = <-urlCh:
	case serr := <-serveDone:
		t.Fatalf("dashboard.Serve exited early: %v", serr)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/state", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var state dashboard.State
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("/api/state HTTP %d", resp.StatusCode)
	}
	err = json.NewDecoder(resp.Body).Decode(&state)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if serr := <-serveDone; serr != nil {
		t.Fatal(serr)
	}
	if len(state.Stores) != 1 || state.Stores[0].PoolReady != 1 || state.Stores[0].DiskBytes <= 0 {
		t.Fatalf("dashboard stores = %+v", state.Stores)
	}
	if len(state.Runs) == 0 || state.Runs[0].Cost == nil {
		t.Fatalf("dashboard runs missing cost: %+v", state.Runs)
	}
	if len(state.Comparisons) == 0 || state.Comparisons[0].Cost == nil {
		t.Fatalf("dashboard comparisons missing cost: %+v", state.Comparisons)
	}
}

func TestPostgresNonCoWCopyAndPool(t *testing.T) {
	t.Parallel()
	requirePostgres(t)
	e := newEnv(t, backends[1])
	e.extras = []string{"DOPPEL_CLONE=copy"}

	var snap engine.SnapshotMeta
	e.ok(&snap, "snapshot", "base")
	if snap.DiskBytes <= 0 {
		t.Fatalf("postgres snapshot disk_bytes = %d", snap.DiskBytes)
	}

	var warm engine.PoolWarmResult
	e.ok(&warm, "pool", "warm", "--size", "2")
	if warm.Ready != 2 || warm.Method != clone.Copy || warm.DiskBytes <= 0 {
		t.Fatalf("postgres warm = %+v", warm)
	}

	out, code := e.doppel("check", "--code", appCopy(t, "", "", ""))
	if code != 0 {
		t.Fatalf("postgres pooled check failed (exit %d): %s", code, out)
	}
	var chk engine.CheckResult
	if err := json.Unmarshal(out, &chk); err != nil {
		t.Fatal(err)
	}
	if chk.Changed || chk.Cost == nil || chk.Cost.ForksCreated != 2 || chk.Cost.PooledForks != 2 || chk.Cost.CloneMethod != clone.Copy {
		t.Fatalf("postgres check cost = %+v (changed=%v)", chk.Cost, chk.Changed)
	}
}
