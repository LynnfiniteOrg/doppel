package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
)

func TestRunScenarioExecutionsParallelismAndOrder(t *testing.T) {
	t.Run("three-way parallel without base setup", func(t *testing.T) {
		var arrived atomic.Int32
		allHere := make(chan struct{})
		wait := func() {
			if arrived.Add(1) == 3 {
				close(allHere)
			}
			select {
			case <-allHere:
			case <-time.After(5 * time.Second):
				t.Error("timed out waiting for 3-way parallel overlap")
			}
		}
		var baseErr, branchErr error
		runScenarioExecutions(false, false, true, wait, wait, wait, &baseErr, &branchErr)
		if arrived.Load() != 3 {
			t.Fatalf("arrived=%d, want 3", arrived.Load())
		}
	})

	t.Run("same checkout without setup still runs three-way parallel", func(t *testing.T) {
		var arrived atomic.Int32
		allHere := make(chan struct{})
		wait := func() {
			if arrived.Add(1) == 3 {
				close(allHere)
			}
			select {
			case <-allHere:
			case <-time.After(5 * time.Second):
				t.Error("timed out waiting for 3-way parallel overlap on same checkout without setup")
			}
		}
		var baseErr, branchErr error
		runScenarioExecutions(true, false, true, wait, wait, wait, &baseErr, &branchErr)
		if arrived.Load() != 3 {
			t.Fatalf("arrived=%d, want 3", arrived.Load())
		}
	})

	t.Run("base setup serializes control after base and skips on baseErr", func(t *testing.T) {
		var mu sync.Mutex
		var order []string
		record := func(name string) {
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
		}
		var baseErr, branchErr error
		runScenarioExecutions(false, true, true,
			func() { record("base") },
			func() {},
			func() { record("control") },
			&baseErr, &branchErr,
		)
		if !reflect.DeepEqual(order, []string{"base", "control"}) {
			t.Fatalf("order=%v, want [base control]", order)
		}

		controlRan := false
		baseErr = errors.New("setup failed")
		runScenarioExecutions(false, true, true,
			func() {},
			func() {},
			func() { controlRan = true },
			&baseErr, &branchErr,
		)
		if controlRan {
			t.Fatal("control ran despite baseErr with baseCheckout.setup")
		}
	})

	t.Run("same checkout with setup serializes base branch control", func(t *testing.T) {
		var order []string
		var baseErr, branchErr error
		runScenarioExecutions(true, true, true,
			func() { order = append(order, "base") },
			func() { order = append(order, "branch") },
			func() { order = append(order, "control") },
			&baseErr, &branchErr,
		)
		if !reflect.DeepEqual(order, []string{"base", "branch", "control"}) {
			t.Fatalf("order=%v, want [base branch control]", order)
		}

		controlRan := false
		branchErr = errors.New("branch failed")
		runScenarioExecutions(true, true, true,
			func() {},
			func() {},
			func() { controlRan = true },
			&baseErr, &branchErr,
		)
		if controlRan {
			t.Fatal("control ran despite branchErr with same && baseCheckout.setup")
		}
	})
}

func TestCheckCacheSnapshotFilesAndFallback(t *testing.T) {
	dir1 := t.TempDir()
	dir2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir1, files.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir1, files.Dir, "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir2, files.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir2, files.Dir, "b.txt"), []byte("world"), 0o644); err != nil {
		t.Fatal(err)
	}

	t1 := time.Now().UTC()
	snap1 := &SnapshotMeta{Name: "base", CreatedAt: t1, Path: dir1}
	snap2 := &SnapshotMeta{Name: "base", CreatedAt: t1.Add(time.Second), Path: dir2}

	cache := newCheckCache(snap1)
	first, err := cache.snapshotFiles(snap1)
	if err != nil {
		t.Fatal(err)
	}
	second, err := cache.snapshotFiles(snap1)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("expected cached *files.Tree pointer to be reused for same snapshot build")
	}
	if _, ok := first.Files["a.txt"]; !ok {
		t.Fatalf("missing a.txt in cached tree: %+v", first.Files)
	}

	other, err := cache.snapshotFiles(snap2)
	if err != nil {
		t.Fatal(err)
	}
	if other == first {
		t.Fatal("expected different snapshot build to bypass cache")
	}
	if _, ok := other.Files["b.txt"]; !ok {
		t.Fatalf("missing b.txt in fallback tree: %+v", other.Files)
	}
}

func TestCompareCheckControlReusesSidesAndMatchesFull(t *testing.T) {
	ctx := context.Background()
	p := newStore(t)
	p.inputDigests = &inputs.DigestCache{}
	fp, _, err := p.fingerprint()
	if err != nil {
		t.Fatal(err)
	}

	tmp := t.TempDir()
	now := time.Now().UTC()
	snapMeta := &SnapshotMeta{
		Name:      "base",
		CreatedAt: now,
		State:     config.State{Type: "sqlite"},
		Inputs:    fp,
	}
	if err := os.MkdirAll(filepath.Join(tmp, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tmp, files.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, files.Dir, "base.txt"), []byte("seed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(tmp, "snapshot.json"), snapMeta); err != nil {
		t.Fatal(err)
	}
	if _, err := p.publish(ctx, "base", tmp, snapMeta, keepExisting); err != nil {
		t.Fatal(err)
	}

	writeForkFile := func(fork, rel, body string) {
		t.Helper()
		path := filepath.Join(p.forkDir(fork), files.Dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	ranFork(t, p, "base", "a")
	ranFork(t, p, "base", "b")
	ranFork(t, p, "base", "c")
	writeForkFile("a", "out.txt", "id=111111\n")
	writeForkFile("b", "out.txt", "id=222222\n")
	writeForkFile("c", "out.txt", "id=333333\n")

	snap, err := p.LoadSnapshot("base")
	if err != nil {
		t.Fatal(err)
	}
	cache := newCheckCache(snap)

	initial, _, cachedBB, err := p.compareCheck(ctx, "a", "b", "", nil, nil, cache, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if initial.Equal || cachedBB == nil || !cachedBB.singleBuild {
		t.Fatalf("expected unequal initial compare with captured cache: equal=%v cached=%+v", initial.Equal, cachedBB)
	}

	reused, err := p.compareCheckControl(ctx, cachedBB, "a", "b", "c", nil, nil, cache)
	if err != nil {
		t.Fatal(err)
	}
	full, err := p.Diff(ctx, "a", "b", "c")
	if err != nil {
		t.Fatal(err)
	}
	if !reused.Equal || !reflect.DeepEqual(reused, full) {
		t.Fatalf("reused controlled diff differs from full Diff:\nreused=%+v\nfull=%+v", reused, full)
	}

	alwaysReport, plainEqual, _, err := p.compareCheck(ctx, "a", "b", "c", nil, nil, cache, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if !alwaysReport.Equal || plainEqual {
		t.Fatalf("expected noisy equal report with plainEqual=false: equal=%v plainEqual=%v", alwaysReport.Equal, plainEqual)
	}

	lockfile := filepath.Join(p.Config.Dir, "package-lock.json")
	if err := os.WriteFile(lockfile, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, err := p.Diff(ctx, "a", "b", "c")
	if err != nil {
		t.Fatal(err)
	}
	if changed.Stale != inputs.Stale || len(changed.StaleInputs) != 1 || len(changed.Warnings) == 0 {
		t.Fatalf("expected stale warning for new lockfile: %+v", changed)
	}
	controlled, err := p.compareCheckControl(ctx, cachedBB, "a", "b", "c", nil, nil, cache)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(controlled, changed) {
		t.Error("auto control missed the lockfile added after the first comparison")
	}
	next, _, _, err := p.compareCheck(ctx, "a", "b", "c", nil, nil, cache, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(next, changed) {
		t.Error("later scenario missed the lockfile added after the first comparison")
	}
	if err := os.Remove(lockfile); err != nil {
		t.Fatal(err)
	}

	tmp2 := t.TempDir()
	snapMeta2 := &SnapshotMeta{
		Name:      "base",
		CreatedAt: now.Add(time.Second),
		State:     config.State{Type: "sqlite"},
		Inputs:    &inputs.Fingerprint{Version: inputs.Version, Config: map[string]string{}, Files: map[string]string{}},
	}
	if err := os.MkdirAll(filepath.Join(tmp2, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tmp2, files.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp2, files.Dir, "base.txt"), []byte("seed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(tmp2, "snapshot.json"), snapMeta2); err != nil {
		t.Fatal(err)
	}
	if _, err := p.publish(ctx, "base", tmp2, snapMeta2, replaceExisting); err != nil {
		t.Fatal(err)
	}
	ranFork(t, p, "base", "c-new")
	writeForkFile("c-new", "out.txt", "id=444444\n")

	fallbackReport, err := p.compareCheckControl(ctx, cachedBB, "a", "b", "c-new", nil, nil, cache)
	if err != nil {
		t.Fatal(err)
	}
	fullNew, err := p.Diff(ctx, "a", "b", "c-new")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fallbackReport, fullNew) {
		t.Fatalf("fallback controlled diff differs from full Diff:\nfallback=%+v\nfull=%+v", fallbackReport, fullNew)
	}
}
