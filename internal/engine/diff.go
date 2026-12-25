package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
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
	r, _, err := p.comparePrepared(ctx, a, b, control, nil, nil, false)
	if err != nil {
		return nil, err
	}
	r.Warnings = append(r.Warnings, p.failedRunWarnings(a, b, control)...)
	if expect != nil {
		r.Expectations = expect.Match(r, scenario)
	}
	p.saveComparison(r, time.Since(start))
	return r, nil
}

func (p *Project) comparePrepared(ctx context.Context, a, b, control string, prepared *preparedSnapshot, preparedForks map[string]preparedFork, wantPlain bool) (r *diff.Report, plainEqual bool, err error) {
	r, plainEqual, _, err = p.compareCheck(ctx, a, b, control, prepared, preparedForks, nil, wantPlain, false)
	return r, plainEqual, err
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
	failed := func(err error) {
		r.Warnings = append(r.Warnings, "record comparison history: "+err.Error())
	}
	b, err := comparisonEvent(r, took)
	if err != nil {
		failed(err)
		return
	}
	write := func() error { return p.writeHistory("comparisons", b) }
	if p.history != nil {
		p.history.add(write, failed)
	} else if err := write(); err != nil {
		failed(err)
	}
}

type forkRead struct {
	sides       []*diff.Side
	forks       []*ForkMeta
	warnings    []string
	stale       inputs.Staleness
	changes     []inputs.Change
	snapName    string
	snapCreated time.Time
	singleBuild bool
}

func (p *Project) withForkRead(ctx context.Context, names []string, prepared *preparedSnapshot, fn func(*forkRead) error) (err error) {
	return p.withForkReadPrepared(ctx, names, prepared, nil, false, fn)
}

func (p *Project) withForkReadPrepared(ctx context.Context, names []string, prepared *preparedSnapshot, preparedForks map[string]preparedFork, standalone bool, fn func(*forkRead) error) (err error) {
	return p.withForkReadCached(ctx, names, prepared, preparedForks, standalone, nil, fn)
}

func (p *Project) withForkReadCached(ctx context.Context, names []string, prepared *preparedSnapshot, preparedForks map[string]preparedFork, standalone bool, cache *checkCache, fn func(*forkRead) error) (err error) {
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
		l, err := p.lockFork(name, false)
		if err != nil {
			return err
		}
		unlocks = append(unlocks, l.unlock)
		locked[name] = true
		p.touchFork(name)
	}
	forks := make([]*ForkMeta, len(names))
	runs := make([][]savedRun, len(names))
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
		f, err := p.readForkMeta(name, p.canonicalForkName(name))
		if err != nil {
			return err
		}
		done, runWarnings, err := p.runsToCompare(f, name)
		if err != nil {
			return err
		}
		forks[i], runs[i] = f, done
		warnings = append(warnings, runWarnings...)
		if !snapshotLocks[f.Snapshot] {
			unlock, err := p.lockSnapshot(ctx, f.Snapshot, false)
			if err != nil {
				return err
			}
			unlocks = append(unlocks, unlock)
			snapshotLocks[f.Snapshot] = true
		}
		made := f.SnapshotCreatedAt
		if made.IsZero() {
			_, made, _ = p.forkBuild(name)
		}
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

	builds := make(map[string]*comparisonBuild, len(snaps))
	for path, s := range snaps {
		b := &comparisonBuild{snapshot: s}
		b.tables = sync.OnceValues(func() ([]state.Table, error) {
			if prepared.matches(s) {
				return prepared.full()
			}
			if b.verifyPG {
				return b.readPostgresBaseline(ctx)
			}
			return loadState(ctx, s)
		})
		builds[path] = b
	}

	var wg sync.WaitGroup
	var firstErr error
	var once sync.Once
	read := func(fn func() error) {
		wg.Go(func() {
			if err := fn(); err != nil {
				once.Do(func() { firstErr = err })
			}
		})
	}
	sides := make([]*diff.Side, len(forks))
	missing := make([]bool, len(forks))
	for i, f := range forks {
		s := forkSnapshots[f.Name]
		build := builds[s.Path]
		pf := preparedForks[f.Name]
		hit := pf.matches(f, s, prepared)
		if !hit && f.Runs == 1 && f.FailedRuns == 0 && !stateDumpEnvBypassed(s.State) {
			info, err := os.Lstat(filepath.Join(f.Path, forkDeltaName))
			if standalone && f.DiskBytes > 0 && errors.Is(err, os.ErrNotExist) {
				missing[i] = tryDelta(s) || s.State.Type == "postgres"
				build.verifyPG = s.State.Type == "postgres"
			}
			if build.signature == nil && (missing[i] || err == nil && info.Mode().IsRegular()) {
				build.signature = sync.OnceValues(func() (string, error) { return deltaSignature(s.Path, s.State) })
			}
		}
		side := &diff.Side{Name: f.Name}
		sides[i] = side
		if hit && pf.callsOK && f.Runs == 1 {
			side.Calls = pf.calls
		} else {
			read(func() error {
				var err error
				side.Calls, err = readCalls(f.Name, runs[i])
				return err
			})
		}
		read(func() error {
			var err error
			side.Files, err = readFiles(f.Path, false)
			if err != nil {
				return fmt.Errorf("read fork:%s: %w", f.Name, err)
			}
			return nil
		})
	}
	for _, b := range builds {
		read(func() error {
			var err error
			b.tree, err = cache.snapshotFiles(b.snapshot)
			if err != nil {
				return fmt.Errorf("read snapshot:%s: %w", b.snapshot.Path, err)
			}
			return nil
		})
		if b.signature != nil {
			wg.Go(func() { _, _ = b.signature() })
		}
		if b.verifyPG || b.signature == nil && !tryDelta(b.snapshot) {
			wg.Go(func() { _, _ = b.tables() })
		}
	}
	for i, f := range forks {
		read(func() error {
			b := builds[forkSnapshots[f.Name].Path]
			return b.readChanges(ctx, f, prepared, preparedForks[f.Name], sides[i], missing[i])
		})
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	for i, f := range forks {
		sides[i].BaseFiles = builds[forkSnapshots[f.Name].Path].tree
	}
	fr := &forkRead{
		sides:       sides,
		forks:       forks,
		warnings:    warnings,
		stale:       stale,
		changes:     changes,
		singleBuild: len(snaps) == 1,
	}
	if len(snaps) == 1 {
		for _, s := range snaps {
			fr.snapName, fr.snapCreated = s.Name, s.CreatedAt
		}
	}
	return fn(fr)
}

type comparisonBuild struct {
	snapshot   *SnapshotMeta
	tables     func() ([]state.Table, error)
	signature  func() (string, error)
	tree       *files.Tree
	verifyPG   bool
	verifiedPG bool
}

func (b *comparisonBuild) readChanges(ctx context.Context, f *ForkMeta, prepared *preparedSnapshot, pf preparedFork, side *diff.Side, missing bool) error {
	var tables []state.Table
	var savedSetup *forkSetup
	var proof *deltaProof
	if pf.matches(f, b.snapshot, prepared) {
		tables, side.Changes = pf.tables, pf.changes
		if onPreparedForkHit != nil {
			onPreparedForkHit(f.Name)
		}
	} else {
		if missing {
			proof = b.beginDelta(f)
		} else if b.signature != nil {
			if d := readForkDelta(b.snapshot, f, b.signature); d != nil {
				side.Changes, savedSetup = d.Changes, d.Setup
			}
		}
		if proof != nil && b.verifyPG {
			var verified bool
			side.Changes, verified = b.readPostgresChanges(ctx, f)
			if !verified {
				proof = nil
			}
		}
		if side.Changes == nil {
			var err error
			tables, side.Changes, err = readForkState(ctx, b.snapshot, f)
			if err != nil {
				return fmt.Errorf("read fork:%s: %w", f.Name, err)
			}
			if side.Changes == nil {
				proof = nil
			}
		}
	}
	baseline, raw, err := readTables(filepath.Join(f.Path, baselineFile))
	hasSetup := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read fork %s's baseline: %w", f.Name, err)
	}
	if hasSetup && savedSetup != nil && savedSetup.Summary != nil && savedSetup.Baseline == sha256.Sum256(raw) {
		side.Setup = savedSetup.Summary
		return nil
	}
	if hasSetup || side.Changes == nil {
		base, err := b.tables()
		if err != nil {
			return fmt.Errorf("read snapshot:%s: %w", b.snapshot.Path, err)
		}
		if hasSetup {
			side.Setup = diff.SummarizeSetup(base, baseline)
		}
		if side.Changes == nil {
			side.Changes = diff.Compute(base, tables)
		}
	}
	if proof != nil && (!hasSetup || b.verifyPG) && ctx.Err() == nil {
		var setup *forkSetup
		if hasSetup {
			setup = &forkSetup{Baseline: sha256.Sum256(raw), Summary: side.Setup}
		}
		saveForkDelta(b.snapshot, f, side.Changes, setup, proof)
	}
	return nil
}

func readForkState(ctx context.Context, snap *SnapshotMeta, fork *ForkMeta) ([]state.Table, diff.Changes, error) {
	st, err := adapters.New(snap.State, nil)
	if err != nil {
		return nil, nil, err
	}
	dir := filepath.Join(fork.Path, "state")
	if d, ok := st.(state.DeltaDumper); ok && tryDelta(snap) {
		if before, after, ok := d.DumpDelta(ctx, filepath.Join(snap.Path, "state"), dir); ok {
			return nil, diff.Compute(before, after), nil
		}
	}
	tables, err := dumpState(ctx, st, dir)
	return tables, nil, err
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

func readCalls(fork string, runs []savedRun) ([]record.Call, error) {
	var all []record.Call
	finish := 0
	for _, run := range runs {
		calls, err := loadCalls(run)
		if err != nil {
			return nil, unreadableRun(fork, run.dir, err)
		}
		earlier := finish
		for _, c := range calls {
			if c.Span != nil {
				c.Span.Start, c.Span.Finish = c.Span.Start+earlier, c.Span.Finish+earlier
				finish = max(finish, c.Span.Finish)
			}
		}
		all = append(all, calls...)
	}
	return all, nil
}

func loadCalls(run savedRun) ([]record.Call, error) {
	calls, err := record.Load(filepath.Join(run.dir, "calls.jsonl"))
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return nil, fmt.Errorf("calls.jsonl: %w", err)
	}
	if err := checkCallCounts(calls, run.calls); err != nil {
		if missing {
			err = errors.New("calls.jsonl is missing")
		}
		return nil, err
	}
	return calls, nil
}

func checkCallCounts(calls []record.Call, counted map[string]int) error {
	found := map[string]int{}
	for _, c := range calls {
		if c.Service == "" {
			return errors.New("calls.jsonl has a line that is not a call")
		}
		found[c.Service]++
	}
	for service, made := range counted {
		if found[service] < made {
			return errors.New("calls.jsonl has fewer calls than run.json counted")
		}
	}
	return nil
}

func readTables(path string) ([]state.Table, []byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var t []state.Table
	err = dec.Decode(&t)
	return t, b, err
}
