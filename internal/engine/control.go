package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
	"github.com/LynnfiniteOrg/doppel/internal/state"
)

var errFallbackFullCompare = errors.New("fallback to full comparison")

type checkCache struct {
	snapName    string
	snapCreated time.Time

	fpOnce sync.Once
	fp     *inputs.Fingerprint

	treeMu sync.Mutex
	tree   *files.Tree
}

func newCheckCache(snap *SnapshotMeta) *checkCache {
	if snap == nil {
		return nil
	}
	return &checkCache{
		snapName:    snap.Name,
		snapCreated: snap.CreatedAt,
	}
}

func (c *checkCache) project(p *Project) *inputs.Fingerprint {
	if c == nil {
		project, _, err := p.fingerprint()
		if err != nil {
			return nil
		}
		return project
	}
	c.fpOnce.Do(func() {
		if project, _, err := p.fingerprint(); err == nil {
			c.fp = project
		}
	})
	return c.fp
}

func (c *checkCache) staleness(p *Project, snapshot *inputs.Fingerprint) (inputs.Staleness, []inputs.Change) {
	if snapshot == nil {
		return inputs.Unknown, nil
	}
	project := c.project(p)
	if project == nil {
		return inputs.Unknown, nil
	}
	return inputs.Check(snapshot, project)
}

func (c *checkCache) projectResolver(p *Project) func(current bool) *inputs.Fingerprint {
	var localOnce sync.Once
	var localFP *inputs.Fingerprint
	var freshOnce sync.Once
	var freshFP *inputs.Fingerprint
	return func(current bool) *inputs.Fingerprint {
		if !current && c != nil {
			freshOnce.Do(func() {
				if proj, _, err := p.fingerprint(); err == nil {
					freshFP = proj
				}
			})
			return freshFP
		}
		if c != nil {
			return c.project(p)
		}
		localOnce.Do(func() {
			if proj, _, err := p.fingerprint(); err == nil {
				localFP = proj
			}
		})
		return localFP
	}
}

func (c *checkCache) snapshotFiles(s *SnapshotMeta) (*files.Tree, error) {
	if c == nil || s.Name != c.snapName || !s.CreatedAt.Equal(c.snapCreated) {
		return readFiles(s.Path, true)
	}
	c.treeMu.Lock()
	defer c.treeMu.Unlock()
	if c.tree != nil {
		return c.tree, nil
	}
	t, err := readFiles(s.Path, true)
	if err != nil {
		return nil, err
	}
	c.tree = t
	return t, nil
}

func runScenarioExecutions(same, baseSetup, always bool, baseRun, branchRun, controlRun func(), baseErr, branchErr *error) {
	if same && baseSetup {
		baseRun()
		branchRun()
		if always && *baseErr == nil && *branchErr == nil {
			controlRun()
		}
		return
	}
	if baseSetup {
		var wg sync.WaitGroup
		wg.Go(func() {
			baseRun()
			if always && *baseErr == nil {
				controlRun()
			}
		})
		wg.Go(branchRun)
		wg.Wait()
		return
	}
	var wg sync.WaitGroup
	wg.Go(baseRun)
	wg.Go(branchRun)
	if always {
		wg.Go(controlRun)
	}
	wg.Wait()
}

type cachedBaseBranch struct {
	sides       [2]*diff.Side
	forks       [2]*ForkMeta
	snapName    string
	snapCreated time.Time
	singleBuild bool
	warnings    []string
	warnedBuild bool
	stale       inputs.Staleness
	changes     []inputs.Change
	seenChanges map[inputs.Change]bool
}

func (p *Project) compareCheck(ctx context.Context, a, b, control string, prepared *preparedSnapshot, preparedForks map[string]preparedFork, cache *checkCache, wantPlain, captureAuto bool) (r *diff.Report, plainEqual bool, cached *cachedBaseBranch, err error) {
	names := []string{a, b}
	if control != "" {
		names = append(names, control)
	}
	err = p.withForkReadCached(ctx, names, prepared, preparedForks, preparedForks == nil, cache, func(read *forkRead) error {
		var c *diff.Side
		if control != "" {
			c = read.sides[2]
		}
		r = diff.Compare(read.sides[0], read.sides[1], c)
		if wantPlain && r.Equal {
			plainEqual = diff.SidesEqual(read.sides[0], read.sides[1])
		}
		r.Stale, r.StaleInputs = read.stale, read.changes
		r.Warnings = append(append([]string{}, read.warnings...), r.Warnings...)
		r.Cost = buildReportCost(read.forks)
		if captureAuto && control == "" && !r.Equal && read.singleBuild {
			cached = &cachedBaseBranch{
				sides:       [2]*diff.Side{read.sides[0], read.sides[1]},
				forks:       [2]*ForkMeta{read.forks[0], read.forks[1]},
				snapName:    read.snapName,
				snapCreated: read.snapCreated,
				singleBuild: read.singleBuild,
				warnings:    append([]string(nil), read.warnings...),
				warnedBuild: len(read.warnedBuilds) > 0,
				stale:       read.stale,
				changes:     append([]inputs.Change(nil), read.changes...),
				seenChanges: maps.Clone(read.seenChanges),
			}
		}
		return nil
	})
	if err != nil {
		return nil, false, nil, err
	}
	return r, plainEqual, cached, nil
}

func (p *Project) compareCheckControl(ctx context.Context, cached *cachedBaseBranch, a, b, control string, prepared *preparedSnapshot, preparedForks map[string]preparedFork, cache *checkCache) (*diff.Report, error) {
	if cached == nil || !cached.singleBuild {
		r, _, _, err := p.compareCheck(ctx, a, b, control, prepared, preparedForks, cache, false, false)
		return r, err
	}
	r, err := p.compareWithReusedBaseBranch(ctx, cached, control, prepared, preparedForks, cache)
	if errors.Is(err, errFallbackFullCompare) {
		r, _, _, err = p.compareCheck(ctx, a, b, control, prepared, preparedForks, cache, false, false)
		return r, err
	}
	return r, err
}

func (p *Project) compareWithReusedBaseBranch(ctx context.Context, cached *cachedBaseBranch, controlName string, prepared *preparedSnapshot, preparedForks map[string]preparedFork, cache *checkCache) (*diff.Report, error) {
	names := []string{cached.forks[0].Name, cached.forks[1].Name, controlName}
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
			return nil, err
		}
		unlocks = append(unlocks, l.unlock)
		locked[name] = true
		p.touchFork(name)
	}

	f, err := p.readForkMeta(controlName, p.canonicalForkName(controlName))
	if err != nil {
		return nil, err
	}
	done, failed, died, _ := p.completedRuns(f.Name)
	f.Runs, f.FailedRuns = len(done), len(failed)
	if f.Runs == 0 {
		return nil, errorf(ErrForkNotRun, "fork %s has no completed run; run it first", controlName)
	}

	unlockSnap, err := p.lockSnapshot(ctx, f.Snapshot, false)
	if err != nil {
		return nil, err
	}
	unlocks = append(unlocks, unlockSnap)

	made := f.SnapshotCreatedAt
	if made.IsZero() {
		_, made, _ = p.forkBuild(controlName)
	}
	s, current, err := p.snapshotBuild(f.Snapshot, made)
	if hasCode(err, ErrSnapshotNotFound) {
		return nil, errorf(ErrSnapshotNotFound, "fork %s was made from snapshot %q, which no longer exists, so its changes can't be computed", controlName, f.Snapshot)
	}
	if err != nil {
		return nil, err
	}
	if s.Name != cached.snapName || !s.CreatedAt.Equal(cached.snapCreated) {
		return nil, errFallbackFullCompare
	}

	warnings := append([]string(nil), cached.warnings...)
	if f.FailedRuns > 0 {
		warnings = append(warnings, fmt.Sprintf("fork %s has %d failed runs: their calls are left out, but any database and file changes they made are included", controlName, f.FailedRuns))
	}
	if died > 0 {
		warnings = append(warnings, fmt.Sprintf("fork %s: the app died during %d of its runs, so they may be incomplete", controlName, died))
	}

	stale := cached.stale
	changes := append([]inputs.Change(nil), cached.changes...)
	seenChanges := maps.Clone(cached.seenChanges)
	if seenChanges == nil {
		seenChanges = map[inputs.Change]bool{}
	}
	projectFor := cache.projectResolver(p)
	status, changed := inputs.Check(s.Inputs, projectFor(current))
	stale = inputs.Worse(stale, status)
	for _, change := range changed {
		if !seenChanges[change] {
			changes = append(changes, change)
			seenChanges[change] = true
		}
	}
	if status == inputs.Stale && !cached.warnedBuild {
		warning := staleWarning(f.Snapshot, changed)
		if !current {
			warning = fmt.Sprintf("forks from an earlier build of snapshot %s are stale (%s); diff uses their original baseline; make new forks to use the current build", f.Snapshot, inputs.Summary(changed))
		}
		warnings = append(warnings, warning)
	}

	b := &comparisonBuild{snapshot: s}
	b.tables = sync.OnceValues(func() ([]state.Table, error) {
		if prepared.matches(s) {
			return prepared.full()
		}
		return loadState(ctx, s)
	})
	pf := preparedForks[f.Name]
	hit := pf.matches(f, s, prepared)
	if !hit && f.Runs == 1 && f.FailedRuns == 0 && !stateDumpEnvBypassed(s.State) {
		if info, err := os.Lstat(filepath.Join(f.Path, forkDeltaName)); err == nil && info.Mode().IsRegular() {
			b.signature = sync.OnceValues(func() (string, error) { return deltaSignature(s.Path, s.State) })
		}
	}

	controlSide := &diff.Side{Name: f.Name}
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
	if hit && pf.callsOK && f.Runs == 1 {
		controlSide.Calls = pf.calls
	} else {
		read(func() error {
			var err error
			controlSide.Calls, err = readCalls(done)
			return err
		})
	}
	read(func() error {
		var err error
		controlSide.Files, err = readFiles(f.Path, false)
		if err != nil {
			return fmt.Errorf("read fork:%s: %w", f.Name, err)
		}
		return nil
	})
	if cached.sides[0].BaseFiles != nil {
		controlSide.BaseFiles = cached.sides[0].BaseFiles
	} else {
		read(func() error {
			var err error
			controlSide.BaseFiles, err = cache.snapshotFiles(s)
			if err != nil {
				return fmt.Errorf("read snapshot:%s: %w", s.Path, err)
			}
			return nil
		})
	}
	if b.signature != nil {
		wg.Go(func() { _, _ = b.signature() })
	}
	if !hit && b.signature == nil && !tryDelta(b.snapshot) {
		wg.Go(func() { _, _ = b.tables() })
	}
	read(func() error {
		return b.readChanges(ctx, f, prepared, pf, controlSide, false)
	})
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}

	r := diff.Compare(cached.sides[0], cached.sides[1], controlSide)
	r.Stale, r.StaleInputs = stale, changes
	r.Warnings = append(append([]string{}, warnings...), r.Warnings...)
	r.Cost = buildReportCost([]*ForkMeta{cached.forks[0], cached.forks[1], f})
	return r, nil
}
