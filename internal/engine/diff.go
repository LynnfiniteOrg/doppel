package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/state"
	"github.com/LynnfiniteOrg/doppel/internal/state/adapters"
)

var onPreparedForkHit func(fork string)

func (p *Project) Diff(ctx context.Context, a, b, control string) (*diff.Report, error) {
	return p.diff(ctx, a, b, control, nil, nil)
}

func (p *Project) DiffWithExpect(ctx context.Context, a, b, control string, expect *diff.Expectations) (*diff.Report, error) {
	return p.diff(ctx, a, b, control, expect, nil)
}

func (p *Project) diff(ctx context.Context, a, b, control string, expect *diff.Expectations, scenario *diff.Finding) (*diff.Report, error) {
	start := time.Now()
	r, _, err := p.compare(ctx, a, b, control)
	if err != nil {
		return nil, err
	}
	if expect != nil {
		r.Expectations = expect.Match(r, scenario)
	}
	p.saveComparison(r, time.Since(start))
	return r, nil
}

func (p *Project) compare(ctx context.Context, a, b, control string) (r, plain *diff.Report, err error) {
	return p.comparePrepared(ctx, a, b, control, nil, nil)
}

func (p *Project) comparePrepared(ctx context.Context, a, b, control string, prepared *preparedSnapshot, preparedForks map[string]preparedFork) (r, plain *diff.Report, err error) {
	names := []string{a, b}
	if control != "" {
		names = append(names, control)
	}
	err = p.withForkReadPrepared(ctx, names, prepared, preparedForks, func(read *forkRead) error {
		var c *diff.Side
		if control != "" {
			c = read.sides[2]
			plain = diff.Compare(read.sides[0], read.sides[1], nil)
			plain.Stale, plain.StaleInputs = read.stale, read.changes
		}
		r = diff.Compare(read.sides[0], read.sides[1], c)
		r.Stale, r.StaleInputs = read.stale, read.changes
		r.Warnings = append(append([]string{}, read.warnings...), r.Warnings...)
		r.Cost = buildReportCost(read.forks)
		if plain != nil {
			plain.Cost = buildReportCost(read.forks[:2])
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return r, plain, nil
}

func forkCost(f *ForkMeta) *diff.ForkCost {
	if f == nil {
		return nil
	}
	disk := f.DiskBytes
	if disk == 0 && f.Path != "" {
		disk = dirBytes(f.Path)
	}
	return &diff.ForkCost{
		CloneMethod: string(f.Method),
		Pooled:      f.Pooled,
		DiskBytes:   disk,
		DeltaBytes:  f.DeltaBytes,
	}
}

func forkMaxRunPeak(f *ForkMeta) int64 {
	if f == nil || f.Path == "" {
		return 0
	}
	entries, err := os.ReadDir(filepath.Join(f.Path, "runs"))
	if err != nil {
		return 0
	}
	var peak int64
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		var rr struct {
			Cost *RunCost `json:"cost"`
		}
		if readJSON(filepath.Join(f.Path, "runs", e.Name(), "run.json"), &rr) == nil && rr.Cost != nil && rr.Cost.PeakDiskBytes > peak {
			peak = rr.Cost.PeakDiskBytes
		}
	}
	return peak
}

func buildReportCost(forks []*ForkMeta) *diff.ReportCost {
	cost := &diff.ReportCost{}
	var maxExcursion int64
	track := func(fc *diff.ForkCost, f *ForkMeta) {
		if fc == nil {
			return
		}
		cost.TotalDiskBytes += fc.DiskBytes
		if p := forkMaxRunPeak(f); p > fc.DiskBytes && p-fc.DiskBytes > maxExcursion {
			maxExcursion = p - fc.DiskBytes
		}
	}
	if len(forks) > 0 {
		cost.A = forkCost(forks[0])
		track(cost.A, forks[0])
	}
	if len(forks) > 1 {
		cost.B = forkCost(forks[1])
		track(cost.B, forks[1])
	}
	if len(forks) > 2 {
		cost.Control = forkCost(forks[2])
		track(cost.Control, forks[2])
	}
	cost.PeakDiskBytes = cost.TotalDiskBytes + maxExcursion
	return cost
}

func (p *Project) saveComparison(r *diff.Report, took time.Duration) {
	if err := p.recordComparison(r, took); err != nil {
		r.Warnings = append(r.Warnings, "record comparison history: "+err.Error())
	}
}

type forkRead struct {
	sides    []*diff.Side
	forks    []*ForkMeta
	warnings []string
	stale    inputs.Staleness
	changes  []inputs.Change
}

func (p *Project) withForkRead(ctx context.Context, names []string, prepared *preparedSnapshot, fn func(*forkRead) error) (err error) {
	return p.withForkReadPrepared(ctx, names, prepared, nil, fn)
}

func (p *Project) withForkReadPrepared(ctx context.Context, names []string, prepared *preparedSnapshot, preparedForks map[string]preparedFork, fn func(*forkRead) error) (err error) {
	var unlocks []func()
	defer func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
	}()
	locked := map[string]bool{}
	for _, name := range names {
		if locked[name] {
			continue
		}
		if _, err := p.LoadFork(name); err != nil {
			return err
		}
		l, err := p.lockFork(name, false)
		if err != nil {
			return err
		}
		unlocks = append(unlocks, l.unlock)
		locked[name] = true
		p.touchFork(name)
	}
	forks := make([]*ForkMeta, len(names))
	snaps := map[string]*SnapshotMeta{}
	var warnings []string
	snapshotLocks := map[string]bool{}
	forkSnapshots := map[string]*SnapshotMeta{}
	stale := inputs.Fresh
	var changes []inputs.Change
	seenChanges := map[inputs.Change]bool{}
	project, _, fingerprintErr := p.fingerprint()
	if fingerprintErr != nil {
		project = nil
	}
	warnedBuilds := map[string]bool{}
	for i, name := range names {
		f, err := p.LoadFork(name)
		if err != nil {
			return err
		}
		forks[i] = f
		if f.Runs == 0 {
			return errorf(ErrForkNotRun, "fork %s has no completed run; run it first", name)
		}
		if f.FailedRuns > 0 {
			warnings = append(warnings, fmt.Sprintf("fork %s has %d failed runs: their calls are left out, but any database and file changes they made are included", name, f.FailedRuns))
		}
		if died, err := p.appDiedRuns(name); err == nil && died > 0 {
			warnings = append(warnings, fmt.Sprintf("fork %s: the app died during %d of its runs, so they may be incomplete", name, died))
		}
		if !snapshotLocks[f.Snapshot] {
			unlock, err := p.lockSnapshot(ctx, f.Snapshot, false)
			if err != nil {
				return err
			}
			unlocks = append(unlocks, unlock)
			snapshotLocks[f.Snapshot] = true
		}
		_, made, _ := p.forkBuild(name)
		s, current, err := p.snapshotBuild(f.Snapshot, made)
		if hasCode(err, ErrSnapshotNotFound) {
			return errorf(ErrSnapshotNotFound, "fork %s was made from snapshot %q, which no longer exists, so its changes can't be computed", name, f.Snapshot)
		}
		if err != nil {
			return err
		}
		snaps[s.Path] = s
		forkSnapshots[f.Name] = s
		status, changed := inputs.Check(s.Inputs, project)
		stale = inputs.Worse(stale, status)
		for _, change := range changed {
			if !seenChanges[change] {
				changes = append(changes, change)
				seenChanges[change] = true
			}
		}
		if status == inputs.Stale && !warnedBuilds[s.Path] {
			warning := staleWarning(f.Snapshot, changed)
			if !current {
				warning = fmt.Sprintf("forks from an earlier build of snapshot %s are stale (%s); diff uses their original baseline; make new forks to use the current build", f.Snapshot, inputs.Summary(changed))
			}
			warnings = append(warnings, warning)
			warnedBuilds[s.Path] = true
		}
	}
	if len(snaps) > 1 {
		warnings = append(warnings, "the forks come from different snapshot builds; each is compared with its own")
	}

	type job struct {
		key      string
		snapshot *SnapshotMeta
		fork     *ForkMeta
		dir      string
	}
	var jobs []job
	for name, s := range snaps {
		jobs = append(jobs, job{"snapshot:" + name, s, nil, s.Path})
	}
	for _, f := range forks {
		jobs = append(jobs, job{"fork:" + f.Name, forkSnapshots[f.Name], f, f.Path})
	}
	tables := map[string][]state.Table{}
	readyChanges := map[string]diff.Changes{}
	trees := map[string]*files.Tree{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	var firstErr error
	for _, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := adapters.New(j.snapshot.State, nil)
			var t []state.Table
			var delta diff.Changes
			isSnapshot := strings.HasPrefix(j.key, "snapshot:")
			if err == nil {
				if isSnapshot && prepared.matches(j.snapshot) {
					t = prepared.tables
				} else if isSnapshot {
					if cached, ok := readStateDump(j.dir, j.snapshot.State); ok {
						t = cached
					} else {
						t, err = dumpState(ctx, st, filepath.Join(j.dir, "state"))
					}
				} else if pf := preparedForks[j.fork.Name]; pf.matches(j.fork, j.snapshot, prepared) {
					t = pf.tables
					delta = pf.changes
					if onPreparedForkHit != nil {
						onPreparedForkHit(j.fork.Name)
					}
				} else {
					t, err = dumpState(ctx, st, filepath.Join(j.dir, "state"))
				}
			}
			var tree *files.Tree
			if err == nil {
				tree, err = readFiles(j.dir, isSnapshot)
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil && firstErr == nil {
				firstErr = fmt.Errorf("read %s: %w", j.key, err)
			}
			tables[j.key] = t
			if delta != nil {
				readyChanges[j.fork.Name] = delta
			}
			trees[j.key] = tree
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}

	sides := make([]*diff.Side, len(forks))
	errs := make([]error, len(forks))
	for i, f := range forks {
		wg.Go(func() {
			calls, err := p.calls(f.Name)
			if err != nil {
				errs[i] = err
				return
			}
			build := "snapshot:" + forkSnapshots[f.Name].Path
			base := tables[build]
			side := &diff.Side{Name: f.Name, Calls: calls, Files: trees["fork:"+f.Name], BaseFiles: trees[build]}
			baseline, err := readTables(filepath.Join(f.Path, baselineFile))
			if err == nil {
				side.Setup = diff.SummarizeSetup(base, baseline)
			} else if !errors.Is(err, os.ErrNotExist) {
				errs[i] = fmt.Errorf("read fork %s's baseline: %w", f.Name, err)
				return
			}
			side.Changes = readyChanges[f.Name]
			if side.Changes == nil {
				side.Changes = diff.Compute(base, tables["fork:"+f.Name])
			}
			sides[i] = side
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return fn(&forkRead{sides: sides, forks: forks, warnings: warnings, stale: stale, changes: changes})
}

func readFiles(dir string, build bool) (*files.Tree, error) {
	root := filepath.Join(dir, files.Dir)
	t, ok := (*files.Tree)(nil), false
	if build {
		t, ok = files.ReadManifest(root, filepath.Join(dir, files.ManifestName))
	}
	if !ok {
		var err error
		if t, err = files.Scan(root); err != nil {
			return nil, err
		}
	}
	objects, err := fakes.Files(filepath.Join(dir, "fakes"))
	if err != nil {
		return nil, err
	}
	maps.Copy(t.Files, objects)
	return t, nil
}

func (p *Project) appDiedRuns(fork string) (int, error) {
	dirs, _, err := p.completedRuns(fork)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, dir := range dirs {
		var r RunResult
		if readJSON(filepath.Join(dir, "run.json"), &r) == nil && r.AppExited {
			n++
		}
	}
	return n, nil
}

func (p *Project) calls(fork string) ([]record.Call, error) {
	dirs, _, err := p.completedRuns(fork)
	if err != nil {
		return nil, err
	}
	var all []record.Call
	for _, dir := range dirs {
		calls, err := record.Load(filepath.Join(dir, "calls.jsonl"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", dir, err)
		}
		all = append(all, calls...)
	}
	return all, nil
}

func readTables(path string) ([]state.Table, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var t []state.Table
	return t, dec.Decode(&t)
}
