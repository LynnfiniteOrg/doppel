package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
	"github.com/LynnfiniteOrg/doppel/internal/shim"
)

func init() {
	diff.RegisterCheckSchema[CheckResult, ScenarioCheckResult]()
}

const (
	ControlOff    = "off"
	ControlAuto   = "auto"
	ControlAlways = "always"
)

const AllScenarios = "all"

type CheckOptions struct {
	Snapshot string

	Scenarios []string

	Parallel int

	Code string

	Base string

	Keep bool

	Expect *diff.Expectations

	AllowStale bool

	Control string

	MaxConcurrentRuns *int

	StillClock bool
}

func DefaultCheckParallel() int { return min(4, max(1, runtime.GOMAXPROCS(0)/2)) }

type CheckTimings struct {
	SnapshotMS int64 `json:"snapshot_ms,omitempty"`
	ForkMS     int64 `json:"fork_ms"`
	RunMS      int64 `json:"run_ms"`
	DiffMS     int64 `json:"diff_ms"`
}

type CheckCost struct {
	ForksCreated   int          `json:"forks_created"`
	PooledForks    int          `json:"pooled_forks,omitempty"`
	CloneMethod    clone.Method `json:"clone_method,omitempty"`
	TotalDiskBytes int64        `json:"total_disk_bytes"`
	DeltaDiskBytes int64        `json:"delta_disk_bytes"`
	PeakDiskBytes  int64        `json:"peak_disk_bytes"`
	Timings        CheckTimings `json:"timings"`
}

type ScenarioCheckResult struct {
	Name string `json:"name"`

	Changed bool       `json:"changed"`
	Base    *RunResult `json:"base"`
	Branch  *RunResult `json:"branch"`

	Control               *RunResult `json:"control"`
	ControlChangedOutcome bool       `json:"control_changed_outcome"`

	StillClock *StillClock `json:"still_clock,omitempty"`

	Diff *diff.Report `json:"diff"`

	Summary  *diff.Summary `json:"summary,omitempty"`
	Coverage *Coverage     `json:"coverage,omitempty"`

	Expectations *diff.ExpectationResult `json:"expectations,omitempty"`

	Forks []string `json:"forks"`
	Kept  bool     `json:"kept"`

	Error      *Error     `json:"error"`
	DurationMS int64      `json:"duration_ms"`
	Cost       *CheckCost `json:"cost,omitempty"`
}

type CheckResult struct {
	Changed               bool             `json:"changed"`
	Snapshot              string           `json:"snapshot"`
	SnapshotBuilt         bool             `json:"snapshot_built"`
	SnapshotRebuiltReason string           `json:"snapshot_rebuilt_reason,omitempty"`
	Stale                 inputs.Staleness `json:"stale"`
	StaleInputs           []inputs.Change  `json:"stale_inputs,omitempty"`
	Warnings              []string         `json:"warnings,omitempty"`

	Base   *RunResult `json:"base"`
	Branch *RunResult `json:"branch"`

	Control *RunResult `json:"control"`

	ControlMode string `json:"control_mode"`

	ControlChangedOutcome bool `json:"control_changed_outcome"`

	StillClock *StillClock `json:"still_clock,omitempty"`

	Diff *diff.Report `json:"diff"`

	Summary  *diff.Summary `json:"summary,omitempty"`
	Coverage *Coverage     `json:"coverage,omitempty"`

	Expectations *diff.ExpectationResult `json:"expectations,omitempty"`

	Scenarios []ScenarioCheckResult `json:"scenarios"`

	Forks      []string   `json:"forks"`
	Kept       bool       `json:"kept"`
	DurationMS int64      `json:"duration_ms"`
	Cost       *CheckCost `json:"cost,omitempty"`
}

func (r CheckResult) MarshalJSON() ([]byte, error) {
	type plain CheckResult
	if len(r.Scenarios) <= 1 {
		return json.Marshal(plain(r))
	}

	return json.Marshal(struct {
		plain
		Base                  *RunResult   `json:"base,omitempty"`
		Branch                *RunResult   `json:"branch,omitempty"`
		Control               *RunResult   `json:"control,omitempty"`
		ControlChangedOutcome bool         `json:"control_changed_outcome,omitempty"`
		Diff                  *diff.Report `json:"diff,omitempty"`
	}{plain: plain(r)})
}

type scenarioPick struct{ name, request string }

func checkScenarios(c *config.Config, path string, names []string) ([]scenarioPick, error) {
	if len(names) == 0 {
		name, err := c.DefaultScenario()
		if err != nil {
			return nil, errorf(ErrScenarioRequired, "%v", err)
		}

		return []scenarioPick{{name, ""}}, nil
	}
	for _, name := range names {
		if name == AllScenarios && len(names) > 1 {
			return nil, errorf(ErrUsage, "--scenario all checks every scenario; give it once, without other --scenario values")
		}
	}
	if names[0] == AllScenarios {
		picks := make([]scenarioPick, 0, len(c.Scenarios))
		for name := range c.Scenarios {
			picks = append(picks, scenarioPick{name, name})
		}
		sort.Slice(picks, func(i, j int) bool { return picks[i].name < picks[j].name })
		return picks, nil
	}
	seen := map[string]bool{}
	var picks []scenarioPick
	for _, name := range names {
		if _, ok := c.Scenarios[name]; !ok {
			return nil, errorf(ErrScenarioNotFound, "%s has no scenario named %q", path, name)
		}
		if !seen[name] {
			picks = append(picks, scenarioPick{name, name})
			seen[name] = true
		}
	}
	return picks, nil
}

type checkFork struct{ base, branch, control string }

var forkPart = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,34}$`)

func checkForkNames(prefix string, picks []scenarioPick) []checkFork {
	parts := make([]string, len(picks))
	if len(picks) > 1 {
		seen := map[string]bool{}
		usable := true
		for i, s := range picks {
			parts[i] = s.name
			lower := strings.ToLower(s.name)
			usable = usable && forkPart.MatchString(s.name) && !seen[lower]
			seen[lower] = true
		}
		if !usable {
			for i := range parts {
				parts[i] = strconv.Itoa(i + 1)
			}
		}
	}
	out := make([]checkFork, len(picks))
	for i := range picks {
		p := prefix
		if parts[i] != "" {
			p += "-" + parts[i]
		}
		out[i] = checkFork{p + "-base", p + "-branch", p + "-control"}
	}
	return out
}

func (p *Project) Check(ctx context.Context, o CheckOptions) (*CheckResult, error) {
	start := time.Now()
	if o.Snapshot == "" {
		o.Snapshot = "base"
	}
	switch o.Control {
	case "":
		o.Control = ControlOff
	case ControlOff, ControlAuto, ControlAlways:
	default:
		return nil, errorf(ErrUsage, "--control is auto, always or off, not %q", o.Control)
	}
	if o.Code == "" {
		return nil, errorf(ErrUsage, "check needs --code: the checkout to check")
	}
	if o.Parallel < 0 {
		return nil, errorf(ErrUsage, "--parallel must be at least 1")
	}
	if o.Parallel == 0 {
		o.Parallel = DefaultCheckParallel()
	}
	if _, err := p.ResolveMaxConcurrentRuns(o.MaxConcurrentRuns); err != nil {
		return nil, err
	}

	baseConfig, err := p.codeConfig(o.Base)
	if err != nil {
		return nil, err
	}
	picks, err := checkScenarios(baseConfig, filepath.Join(baseConfig.Dir, p.ConfigFile), o.Scenarios)
	if err != nil {
		return nil, err
	}
	res := &CheckResult{Snapshot: o.Snapshot, ControlMode: o.Control, Scenarios: []ScenarioCheckResult{}, Forks: []string{}}
	defer func() { res.DurationMS = time.Since(start).Milliseconds() }()
	branchConfig, err := p.codeConfig(o.Code)
	if err != nil {
		return res, err
	}
	if runtime.GOOS == "linux" {
		var probe sync.WaitGroup
		probe.Go(func() { _ = shim.KernelAvailable() })
		defer probe.Wait()
	}
	project := *p
	project.inputDigests = &inputs.DigestCache{}
	project.history = &historyWrites{}
	p = &project
	defer p.history.wait()
	snapStart := time.Now()
	if err := p.readyCheckSnapshot(ctx, o, res); err != nil {
		return res, err
	}
	snapshotMS := time.Since(snapStart).Milliseconds()
	if len(o.Scenarios) == 1 && o.Scenarios[0] == AllScenarios {
		var only []string
		for name := range branchConfig.Scenarios {
			if _, ok := baseConfig.Scenarios[name]; !ok {
				only = append(only, name)
			}
		}
		sort.Strings(only)
		for _, name := range only {
			res.Warnings = append(res.Warnings, fmt.Sprintf("scenario %q is only in the branch's config, so it wasn't checked: base has nothing to compare it with", name))
		}
	}

	unlockSnapshot, err := p.lockSnapshot(ctx, o.Snapshot, false)
	if err != nil {
		return res, err
	}
	snap, err := p.LoadSnapshot(o.Snapshot)
	if err != nil {
		unlockSnapshot()
		return res, err
	}
	cache := newCheckCache(snap)
	res.Stale, res.StaleInputs = p.staleness(snap.Inputs)
	eph, warning := p.openEphemeral(snap, o.Keep)
	if warning != "" {
		res.Warnings = append(res.Warnings, warning)
	}
	p.ephemeral = eph
	defer eph.close()
	token := make([]byte, 4)
	if _, err := rand.Read(token); err != nil {
		unlockSnapshot()
		return res, err
	}
	names := checkForkNames("check-"+hex.EncodeToString(token), picks)
	res.Scenarios = make([]ScenarioCheckResult, len(picks))
	errs := make([]error, len(picks))
	var runnable []int
	for i, pick := range picks {
		res.Scenarios[i] = ScenarioCheckResult{Name: pick.name, Forks: []string{}}

		if _, ok := branchConfig.Scenarios[pick.request]; pick.request != "" && !ok {
			errs[i] = errorf(ErrScenarioNotFound, "%s has no scenario named %q", filepath.Join(branchConfig.Dir, p.ConfigFile), pick.request)
			continue
		}
		runnable = append(runnable, i)
	}
	if err := ctx.Err(); err != nil {
		unlockSnapshot()
		return res, err
	}
	outcomes := make([]scenarioOutcome, len(picks))
	disks := newDiskTracker()
	forksDone := unlockSnapshot
	var pgCache *preparedSnapshot
	if len(runnable) > 0 && snap.State.Type == "postgres" {
		pgCache, forksDone = preparePostgresSnapshot(snap, unlockSnapshot)
		defer func() { <-pgCache.cacheReady }()
	}
	firstWave := min(o.Parallel, len(runnable))
	unpooled := false
	if firstWave > 1 && (pgCache != nil || tryDelta(snap)) {
		unpooled = p.poolEmpty(snap)
	}
	startAsCloned := unpooled && pgCache != nil && !baseConfig.Run.NeedsCheckoutLock() && !branchConfig.Run.NeedsCheckoutLock()
	cloneLocked := func(i int) {
		errs[i] = p.createCheckForks(snap, &res.Scenarios[i], names[i], o.Control, &outcomes[i], disks, func(name string) (*ForkMeta, error) {
			return p.forkSnapshot(snap, name)
		})
	}
	if !startAsCloned {
		var clones sync.WaitGroup
		for _, i := range runnable[:firstWave] {
			if unpooled && tryDelta(snap) {
				clones.Go(func() { cloneLocked(i) })
			} else {
				cloneLocked(i)
			}
		}
		clones.Wait()
		forksDone()
	}
	same := sameCheckout(baseConfig.Dir, branchConfig.Dir)
	shared := baseConfig.Run.NeedsCheckoutLock() || same && branchConfig.Run.NeedsCheckoutLock()
	runStill, skipStill := stillClockApplies(baseConfig, branchConfig)
	cr := &checkRun{o: o, still: o.StillClock && runStill, stillSkipped: o.StillClock && skipStill, snap: snap, cache: cache, same: same, baseCheckout: newCheckout(shared), keeper: &forkKeeper{toFork: len(runnable) - firstWave}, disks: disks, saves: &comparisonSaves{p: p, reports: make([]*savedComparison, len(picks))}}
	for i := range picks {
		if !slices.Contains(runnable, i) {
			cr.saves.done(i, nil, 0)
		}
	}
	cr.snapCache = pgCache
	if len(runnable) > 0 && snap.State.Type == "sqlite" {
		cr.snapCache, _ = p.prepareSnapshot(ctx, snap)
	}
	cr.branchCheckout = cr.baseCheckout
	if !same {
		cr.branchCheckout = newCheckout(branchConfig.Run.NeedsCheckoutLock())
	}

	cleanupErrs := make([]error, len(picks))
	remove := func(held []heldForks) {
		for _, h := range held {
			for _, name := range h.forks {
				if err := p.dropFork(name); err != nil {
					if cleanupErrs[h.scenario] == nil {
						cleanupErrs[h.scenario] = err
					}
				} else {
					disks.drop(name)
				}
			}
		}
	}
	slots := make(chan struct{}, o.Parallel)
	var wg sync.WaitGroup
	for n, i := range runnable {
		slots <- struct{}{}
		if startAsCloned && n < firstWave {
			cloneLocked(i)
			if n+1 == firstWave {
				forksDone()
			}
		}
		var held []heldForks
		if err := ctx.Err(); err != nil && errs[i] == nil {
			errs[i] = err
			if n >= firstWave {
				held = cr.keeper.forked(false)
			}
			s := &res.Scenarios[i]
			s.Kept = o.Keep && len(s.Forks) > 0
			for _, name := range s.Forks {
				if !o.Keep {
					if p.dropFork(name) != nil {
						s.Kept = true
					} else {
						disks.drop(name)
					}
				}
			}
			if !s.Kept {
				s.Forks = []string{}
			}
		} else if n >= firstWave {
			errs[i] = p.createCheckForks(snap, &res.Scenarios[i], names[i], o.Control, &outcomes[i], disks, func(name string) (*ForkMeta, error) {
				return p.forkBuildOf(ctx, snap, name)
			})
			held = cr.keeper.forked(errs[i] == nil)
		}
		if errs[i] == nil {
			wg.Go(func() {
				defer func() { <-slots }()
				started := time.Now()
				s := &res.Scenarios[i]
				errs[i] = p.checkScenario(ctx, cr, i, s, picks[i].request, names[i], &outcomes[i])
				s.DurationMS = time.Since(started).Milliseconds()
			})
		} else {
			cr.saves.done(i, nil, 0)
			<-slots
		}
		remove(held)
	}
	wg.Wait()
	cr.saves.flush()
	remove(cr.keeper.drain())
	for i, err := range cleanupErrs {
		if err != nil {
			res.Scenarios[i].Kept = true
			if errs[i] == nil {
				errs[i] = err
			}
		}
	}
	if eph != nil {
		for i := range res.Scenarios {
			s := &res.Scenarios[i]
			if !s.Kept {
				continue
			}
			kept := []string{}
			for _, name := range s.Forks {
				if err := p.keepEphemeral(name); err != nil {
					disks.drop(name)
					if errs[i] == nil {
						errs[i] = err
					}
					continue
				}
				kept = append(kept, name)
			}
			s.Forks, s.Kept = kept, len(kept) > 0
		}
	}

	if o.Expect != nil {
		var reports []diff.ScenarioReport
		var owners []int
		for i := range res.Scenarios {
			if s := &res.Scenarios[i]; s.Diff != nil && errs[i] == nil && outcomes[i].verdict == nil {
				reports = append(reports, diff.ScenarioReport{Name: s.Name, Report: s.Diff, Outcome: outcomes[i].scenario, StillOutcome: outcomes[i].stillScenario})
				owners = append(owners, i)
			}
		}
		if len(reports) > 0 {
			overall, each := o.Expect.MatchCompared(reports, len(res.Scenarios))
			res.Expectations = overall
			for j, i := range owners {
				res.Scenarios[i].Diff.Expectations = each[j]
				res.Scenarios[i].Expectations = each[j]
			}
		}
	}
	for i := range outcomes {
		if out := &outcomes[i]; errs[i] == nil && out.stillErr != nil {
			s := &res.Scenarios[i]
			if s.Expectations != nil && s.Expectations.AsExpected || s.Expectations == nil && !s.Changed {
				errs[i] = out.stillErr
			} else {
				w := fmt.Sprintf("scenario %q: bugs that need two requests in the same second were not tested, because %s.", s.Name, checkError(out.stillErr).Message)
				out.warnings = append(out.warnings, w)
				s.Diff.Warnings = append(s.Diff.Warnings, w)
				if s.Kept && !o.Keep {
					s.Kept = false
					for _, name := range s.Forks {
						if err := p.dropFork(name); err != nil {
							s.Kept, errs[i] = true, err
						}
					}
				}
			}
		}
	}
	p.history.wait()
	failed, firstFailed := 0, -1
	totalCost := &CheckCost{Timings: CheckTimings{SnapshotMS: snapshotMS}}
	var maxScenarioPeak int64
	for i := range res.Scenarios {
		s := &res.Scenarios[i]
		if s.Cost == nil && outcomes[i].forksCreated > 0 {
			var total int64
			for _, b := range outcomes[i].forkBytes {
				total += b
			}
			s.Cost = &CheckCost{
				ForksCreated:   outcomes[i].forksCreated,
				PooledForks:    outcomes[i].pooledForks,
				CloneMethod:    outcomes[i].cloneMethod,
				TotalDiskBytes: total,
				PeakDiskBytes:  max(outcomes[i].initialDisk, total),
				Timings:        CheckTimings{ForkMS: outcomes[i].forkMS},
			}
		}
		if s.Cost != nil {
			totalCost.ForksCreated += s.Cost.ForksCreated
			totalCost.PooledForks += s.Cost.PooledForks
			if totalCost.CloneMethod == "" {
				totalCost.CloneMethod = s.Cost.CloneMethod
			}
			totalCost.TotalDiskBytes += s.Cost.TotalDiskBytes
			totalCost.DeltaDiskBytes += s.Cost.DeltaDiskBytes
			if s.Cost.PeakDiskBytes > maxScenarioPeak {
				maxScenarioPeak = s.Cost.PeakDiskBytes
			}
			totalCost.Timings.ForkMS += s.Cost.Timings.ForkMS
			totalCost.Timings.RunMS += s.Cost.Timings.RunMS
			totalCost.Timings.DiffMS += s.Cost.Timings.DiffMS
		}
		if errs[i] == nil && outcomes[i].verdict != nil {
			errs[i] = outcomes[i].verdict
		}
		if errs[i] == nil {
			res.Warnings = append(res.Warnings, outcomes[i].warnings...)
		} else {
			res.Warnings = append(res.Warnings, ScenarioWarning(s.Name, errs[i]))
			s.Error = checkError(errs[i])
			failed++
			if firstFailed < 0 {
				firstFailed = i
			}
		}
		errCode := ""
		if s.Error != nil {
			errCode = string(s.Error.Code)
		}
		s.Summary = diff.SummarizeScenario(s.Name, s.Diff, outcomes[i].scenario, errCode, outcomes[i].stillScenario)
		if s.Branch != nil && s.Branch.Coverage != nil {
			s.Coverage = s.Branch.Coverage
		}
		if w := clockDrift(s); w != "" {
			res.Warnings = append(res.Warnings, w)
		}
		if w := stillReplayGap(s, o.Snapshot); w != "" {
			res.Warnings = append(res.Warnings, w)
		}
		if w := replayGap(s, o.Snapshot); w != "" {
			res.Warnings = append(res.Warnings, w)
		}
		res.Changed = res.Changed || s.Changed
		res.Kept = res.Kept || s.Kept
		res.Forks = append(res.Forks, s.Forks...)
	}
	totalCost.PeakDiskBytes = max(disks.peakBytes(), maxScenarioPeak)
	res.Cost = totalCost
	if len(res.Scenarios) == 1 {
		s := res.Scenarios[0]
		res.Base, res.Branch, res.Control, res.ControlChangedOutcome, res.Diff, res.Summary, res.Coverage = s.Base, s.Branch, s.Control, s.ControlChangedOutcome, s.Diff, s.Summary, s.Coverage
		res.StillClock = s.StillClock
		if firstFailed == 0 {
			return res, errs[0]
		}
	} else if len(res.Scenarios) > 1 {
		sumInputs := make([]diff.ScenarioSummaryInput, len(res.Scenarios))
		covs := make([]*Coverage, len(res.Scenarios))
		for i := range res.Scenarios {
			s := &res.Scenarios[i]
			errCode := ""
			if s.Error != nil {
				errCode = string(s.Error.Code)
			}
			sumInputs[i] = diff.ScenarioSummaryInput{
				Name:         s.Name,
				Report:       s.Diff,
				Outcome:      outcomes[i].scenario,
				StillOutcome: outcomes[i].stillScenario,
				ErrorCode:    errCode,
			}
			covs[i] = s.Coverage
		}
		res.Summary = diff.SummarizeCheck(sumInputs)
		res.Coverage = MergeCoverage(covs...)
	}
	if firstFailed >= 0 {
		s := res.Scenarios[firstFailed]
		msg := fmt.Sprintf("scenario %q: %s", s.Name, s.Error.Message)
		if failed > 1 {
			msg += fmt.Sprintf(" (%d more scenarios failed; see check.scenarios)", failed-1)
		}
		return res, &Error{Code: s.Error.Code, Message: msg}
	}
	return res, nil
}

func (p *Project) readyCheckSnapshot(ctx context.Context, o CheckOptions, res *CheckResult) error {
	if build, _, _, err := p.checkSnapshotNeeds(ctx, o, res); err != nil || !build {
		return err
	}
	unlock, err := p.lockBuild(ctx, o.Snapshot)
	if err != nil {
		return err
	}
	defer unlock()

	build, replace, reason, err := p.checkSnapshotNeeds(ctx, o, res)
	if err != nil || !build {
		return err
	}

	if _, err := p.Snapshot(ctx, o.Snapshot, SnapshotOptions{Replace: replace, UnlessSame: replace}); err != nil && !hasCode(err, ErrSnapshotExists) {
		return err
	} else if err == nil {
		res.SnapshotBuilt = true
		res.SnapshotRebuiltReason = reason
	}
	return nil
}

func (p *Project) checkSnapshotNeeds(ctx context.Context, o CheckOptions, res *CheckResult) (build, replace bool, reason string, err error) {
	snap, err := p.loadSnapshot(ctx, o.Snapshot)
	if err != nil && !hasCode(err, ErrSnapshotNotFound) {
		return false, false, "", err
	}
	if err == nil {
		res.Stale, res.StaleInputs = p.staleness(snap.Inputs)
		if res.Stale == inputs.Stale {
			if o.AllowStale {
				res.Warnings = append(res.Warnings, staleWarning(o.Snapshot, res.StaleInputs)+"; using it because --allow-stale was passed")
			} else {
				if snap.HTTPRecorded {
					return false, false, "", errorf(ErrSnapshotStale, "snapshot %q is stale (%s) and has HTTP recordings; rebuild explicitly with snapshot %s --replace --record, or pass --allow-stale", o.Snapshot, inputs.Summary(res.StaleInputs), o.Snapshot)
				}
				return true, true, inputs.Summary(res.StaleInputs), nil
			}
		}
		return false, false, "", nil
	}
	return true, false, "", nil
}

func (p *Project) poolEmpty(snap *SnapshotMeta) bool {
	if snap.CreatedAt.IsZero() {
		return true
	}
	dir, err := p.ownPoolDir(snap.Name, false)
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	f, err := os.Open(dir)
	if err != nil {
		return false
	}
	defer f.Close()
	want := buildTag(snap.CreatedAt)
	copyOnly := os.Getenv("DOPPEL_CLONE") == string(clone.Copy)
	for {
		entries, err := f.ReadDir(64)
		for _, e := range entries {
			if tag, method, ok := parsePoolEntryName(e.Name()); ok && e.IsDir() && tag == want && (!copyOnly || method == clone.Copy) {
				return false
			}
		}
		if errors.Is(err, io.EOF) {
			return true
		}
		if err != nil {
			return false
		}
	}
}

func (p *Project) createCheckForks(snap *SnapshotMeta, s *ScenarioCheckResult, names checkFork, control string, out *scenarioOutcome, disks *diskTracker, create func(string) (*ForkMeta, error)) error {
	start := time.Now()
	parallel := false
	if snap.DiskBytes >= 16<<20 && (snap.State.Type == "sqlite" || snap.State.Type == "postgres") {
		parallel = p.poolEmpty(snap)
	}
	var branch *ForkMeta
	var branchErr error
	var wg sync.WaitGroup
	if parallel {
		wg.Go(func() { branch, branchErr = create(names.branch) })
	}
	err := forkScenario(s, names, control, func(name string) error {
		var m *ForkMeta
		var err error
		if parallel && name == names.branch {
			wg.Wait()
			m, err = branch, branchErr
		} else {
			m, err = create(name)
		}
		if err == nil {
			out.recordFork(m, disks)
			out.initialDisk += m.DiskBytes
		}
		return err
	})
	wg.Wait()
	out.forkMS = time.Since(start).Milliseconds()
	if err != nil && len(s.Forks) == 0 && branch != nil {
		out.recordFork(branch, disks)
		out.initialDisk += branch.DiskBytes
		_, _, dropErr := p.removeForkIf(branch.Name, func(m ForkMeta) (bool, error) {
			return !m.CreatedAt.Equal(branch.CreatedAt), nil
		})
		if dropErr != nil && !hasCode(dropErr, ErrForkNotFound) {
			s.Kept = true
			s.Forks = append(s.Forks, branch.Name)
		} else {
			disks.drop(branch.Name)
		}
	}
	return err
}

func forkScenario(s *ScenarioCheckResult, f checkFork, control string, fork func(name string) error) error {
	names := []string{f.base, f.branch}
	if control == ControlAlways {
		names = append(names, f.control)
	}
	for _, name := range names {
		if err := fork(name); err != nil {
			s.Kept = len(s.Forks) > 0
			return err
		}
		s.Forks = append(s.Forks, name)
	}
	return nil
}

type checkRun struct {
	o CheckOptions

	saves *comparisonSaves

	snap      *SnapshotMeta
	snapCache *preparedSnapshot
	cache     *checkCache

	still, stillSkipped          bool
	same                         bool
	baseCheckout, branchCheckout *checkout
	keeper                       *forkKeeper
	disks                        *diskTracker
}

type savedComparison struct {
	report *diff.Report
	took   time.Duration
}

type comparisonSaves struct {
	p       *Project
	mu      sync.Mutex
	reports []*savedComparison
	next    int
}

func (c *comparisonSaves) done(i int, report *diff.Report, took time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reports[i] = &savedComparison{report, took}
	for c.next < len(c.reports) && c.reports[c.next] != nil {
		c.save(c.reports[c.next])
		c.next++
	}
}

func (c *comparisonSaves) flush() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for ; c.next < len(c.reports); c.next++ {
		if c.reports[c.next] != nil {
			c.save(c.reports[c.next])
		}
	}
}

func (c *comparisonSaves) save(s *savedComparison) {
	if s.report != nil {
		c.p.saveComparison(s.report, s.took)
	}
}

type diskHooks struct {
	enterRun func(fork, forkPath, tempDir string)
	leaveRun func(fork string)
	onTurn   func(fork string, begins bool)
	sample   func(fork string, forkBytes, tempBytes int64)
}

func (h *diskHooks) turn(fork string, begins bool) {
	if h != nil && h.onTurn != nil {
		h.onTurn(fork, begins)
	}
}

type activeRunPaths struct {
	forkPath string
	tempDir  string
}

type diskTracker struct {
	mu        sync.Mutex
	live      map[string]int64
	active    map[string]activeRunPaths
	peak      int64
	coalescer pathCoalescer
}

func newDiskTracker() *diskTracker {
	return &diskTracker{live: map[string]int64{}, active: map[string]activeRunPaths{}}
}

func (d *diskTracker) enterRun(name, forkPath, tempDir string) {
	if d == nil || name == "" {
		return
	}
	d.mu.Lock()
	d.active[name] = activeRunPaths{forkPath: forkPath, tempDir: tempDir}
	d.mu.Unlock()
}

func (d *diskTracker) leaveRun(name string) {
	if d == nil || name == "" {
		return
	}
	d.mu.Lock()
	delete(d.active, name)
	d.mu.Unlock()
}

func (d *diskTracker) set(name string, bytes int64) {
	if d == nil || name == "" {
		return
	}
	d.mu.Lock()
	prev, had := d.live[name]
	d.live[name] = bytes
	if len(d.active) == 0 {
		var cur int64
		for _, v := range d.live {
			cur += v
		}
		if cur > d.peak {
			d.peak = cur
		}
		d.mu.Unlock()
		return
	}
	if had && prev == bytes {
		if _, isActive := d.active[name]; !isActive {
			d.mu.Unlock()
			return
		}
	}
	liveSnap := maps.Clone(d.live)
	activeSnap := maps.Clone(d.active)
	d.mu.Unlock()
	d.updatePeakFromSnapshot(name, bytes, 0, liveSnap, activeSnap, d.coalescer.measure)
}

func (d *diskTracker) sample(name string, forkBytes, tempBytes int64, measure func(string) int64) {
	if d == nil || name == "" {
		return
	}
	d.mu.Lock()
	d.live[name] = forkBytes
	liveSnap := maps.Clone(d.live)
	activeSnap := maps.Clone(d.active)
	d.mu.Unlock()
	d.updatePeakFromSnapshot(name, forkBytes, tempBytes, liveSnap, activeSnap, measure)
}

func (d *diskTracker) updatePeakFromSnapshot(name string, forkBytes, tempBytes int64, liveSnap map[string]int64, activeSnap map[string]activeRunPaths, measure func(string) int64) {
	var total int64
	var paths []string
	for k, cached := range liveSnap {
		if k == name {
			total += forkBytes + tempBytes
			continue
		}
		if ap, ok := activeSnap[k]; ok {
			if ap.forkPath != "" {
				paths = append(paths, ap.forkPath)
			} else {
				total += cached
			}
			if ap.tempDir != "" {
				paths = append(paths, ap.tempDir)
			}
		} else {
			total += cached
		}
	}
	total += measureDiskPaths(paths, measure)

	d.mu.Lock()
	if total > d.peak {
		d.peak = total
	}
	d.mu.Unlock()
}

func (d *diskTracker) peakBytes() int64 {
	if d == nil {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.peak
}

func (d *diskTracker) drop(name string) {
	if d == nil || name == "" {
		return
	}
	d.mu.Lock()
	delete(d.live, name)
	delete(d.active, name)
	d.mu.Unlock()
}

type forkKeeper struct {
	mu sync.Mutex

	toFork int
	held   []heldForks
}

type heldForks struct {
	scenario int
	forks    []string
}

func (k *forkKeeper) hold(scenario int, forks []string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.toFork == 0 {
		return false
	}
	k.held = append(k.held, heldForks{scenario, forks})
	return true
}

func (k *forkKeeper) forked(ok bool) []heldForks {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.toFork--
	if !ok && k.toFork > 0 {
		return nil
	}
	held := k.held
	k.held = nil
	return held
}

func (k *forkKeeper) drain() []heldForks {
	k.mu.Lock()
	defer k.mu.Unlock()
	held := k.held
	k.held = nil
	return held
}

type scenarioOutcome struct {
	scenario      *diff.Finding
	stillScenario *diff.Finding
	verdict       error

	stillRuns []*RunResult
	stillErr  error
	warnings  []string

	took time.Duration

	forksCreated int
	pooledForks  int
	cloneMethod  clone.Method
	forkMS       int64
	initialDisk  int64
	forkBytes    map[string]int64
}

func (out *scenarioOutcome) recordFork(m *ForkMeta, disks *diskTracker) {
	out.forksCreated++
	if m.Pooled {
		out.pooledForks++
	}
	if out.cloneMethod == "" {
		out.cloneMethod = m.Method
	}
	if out.forkBytes == nil {
		out.forkBytes = map[string]int64{}
	}
	out.forkBytes[m.Name] = m.DiskBytes
	disks.set(m.Name, m.DiskBytes)
}

func (p *Project) checkScenario(ctx context.Context, cr *checkRun, i int, s *ScenarioCheckResult, request string, f checkFork, out *scenarioOutcome) (err error) {
	o, snap, same, baseCheckout, branchCheckout := cr.o, cr.snap, cr.same, cr.baseCheckout, cr.branchCheckout
	scenarioDisks := newDiskTracker()
	for name, b := range out.forkBytes {
		scenarioDisks.set(name, b)
	}
	hooks := &diskHooks{
		enterRun: func(fork, forkPath, tempDir string) {
			scenarioDisks.enterRun(fork, forkPath, tempDir)
			cr.disks.enterRun(fork, forkPath, tempDir)
		},
		leaveRun: func(fork string) {
			scenarioDisks.leaveRun(fork)
			cr.disks.leaveRun(fork)
		},
		sample: func(fork string, b, tempBytes int64) {
			measure := newDiskSampleWith(cr.disks.coalescer.measure)
			scenarioDisks.sample(fork, b, tempBytes, measure)
			cr.disks.sample(fork, b, tempBytes, measure)
		},
	}
	var runMS, diffMS int64
	finalizeCost := func() {
		var totalDisk, deltaDisk int64
		for _, b := range out.forkBytes {
			totalDisk += b
		}
		runs := append([]*RunResult{s.Base, s.Branch, s.Control}, out.stillRuns...)
		for _, r := range runs {
			if r == nil || r.Cost == nil {
				continue
			}
			deltaDisk += r.Cost.DiskDeltaBytes
			if r.Cost.DiskAfterBytes > 0 {
				if _, ok := out.forkBytes[r.Fork]; !ok {
					totalDisk += r.Cost.DiskAfterBytes
				}
			}
		}
		s.Cost = &CheckCost{
			ForksCreated:   out.forksCreated,
			PooledForks:    out.pooledForks,
			CloneMethod:    out.cloneMethod,
			TotalDiskBytes: totalDisk,
			DeltaDiskBytes: deltaDisk,
			PeakDiskBytes:  max(out.initialDisk, totalDisk, scenarioDisks.peakBytes()),
			Timings: CheckTimings{
				ForkMS: out.forkMS,
				RunMS:  runMS,
				DiffMS: diffMS,
			},
		}
	}
	defer func() {
		saved := s.Diff
		if out.verdict != nil || err != nil || out.stillErr != nil && !s.Changed {
			saved = nil
		}
		cr.saves.done(i, saved, out.took)
		finalizeCost()
		s.Kept = len(s.Forks) > 0 && (o.Keep || err != nil || out.stillErr != nil && (!s.Changed || o.Expect != nil))
		if s.Kept || cr.keeper.hold(i, s.Forks) {
			return
		}
		rerrs := make([]error, len(s.Forks))
		var rwg sync.WaitGroup
		for j, name := range s.Forks {
			rwg.Go(func() {
				rerr := p.dropFork(name)
				if rerr == nil {
					cr.disks.drop(name)
				}
				rerrs[j] = rerr
			})
		}
		rwg.Wait()
		for _, rerr := range rerrs {
			if rerr != nil {
				s.Kept = true
				err = rerr
				return
			}
		}
	}()

	prepared := cr.snapCache
	var baseErr, branchErr, controlErr error
	baseDump, branchDump, controlDump := preparedFork{keep: o.Keep}, preparedFork{keep: o.Keep}, preparedFork{keep: o.Keep}
	baseRun := func() {
		s.Base, baseErr = p.runCoordinatedCached(ctx, f.base, RunOptions{Scenario: request, Code: o.Base, MaxConcurrentRuns: o.MaxConcurrentRuns}, baseCheckout, &baseDump, hooks, cr.snapCache)
	}
	branchRun := func() {
		s.Branch, branchErr = p.runCoordinatedCached(ctx, f.branch, RunOptions{Scenario: request, Code: o.Code, MaxConcurrentRuns: o.MaxConcurrentRuns}, branchCheckout, &branchDump, hooks, cr.snapCache)
	}
	controlRun := func() {
		s.Control, controlErr = p.runCoordinatedCached(ctx, f.control, RunOptions{Scenario: request, Code: o.Base, MaxConcurrentRuns: o.MaxConcurrentRuns}, baseCheckout, &controlDump, hooks, cr.snapCache)
	}
	always := o.Control == ControlAlways
	recordRunCost := func(r *RunResult) {
		if r == nil || r.Cost == nil {
			return
		}
		if out.forkBytes == nil {
			out.forkBytes = map[string]int64{}
		}
		out.forkBytes[r.Fork] = r.Cost.DiskAfterBytes
		scenarioDisks.set(r.Fork, r.Cost.DiskAfterBytes)
		cr.disks.set(r.Fork, r.Cost.DiskAfterBytes)
	}
	var still *stillRuns
	if cr.still {
		still = p.newStillRuns(ctx, cr, request, f, hooks)
		if !baseCheckout.setup && !branchCheckout.setup && !p.limitsRuns(o.MaxConcurrentRuns) {
			still.start(1)
		}
		defer still.stop(s, out, cr.disks)
	}
	runStart := time.Now()
	runScenarioExecutions(same, baseCheckout.setup, always, baseRun, branchRun, controlRun, &baseErr, &branchErr)
	runMS += time.Since(runStart).Milliseconds()
	recordRunCost(s.Base)
	recordRunCost(s.Branch)
	recordRunCost(s.Control)
	if err := firstError(baseErr, branchErr); err != nil {
		return err
	}
	preparedForks := map[string]preparedFork{
		f.base:    baseDump,
		f.branch:  branchDump,
		f.control: controlDump,
	}
	diffStart := time.Now()
	var r *diff.Report
	var plainEqual bool
	var cachedBB *cachedBaseBranch
	if always && controlErr == nil && !s.controlUnusable() {
		r, plainEqual, _, err = p.compareCheck(ctx, f.base, f.branch, f.control, prepared, preparedForks, cr.cache, true, false)
	} else {
		r, _, cachedBB, err = p.compareCheck(ctx, f.base, f.branch, "", prepared, preparedForks, cr.cache, false, o.Control == ControlAuto)
	}
	if err != nil {
		return err
	}
	out.took = time.Since(diffStart)
	diffMS += out.took.Milliseconds()
	out.scenario = diff.ScenarioDifference(s.Base.OK, s.Base.ExitCode, s.Branch.OK, s.Branch.ExitCode)
	exitsDiffer := out.scenario != nil
	if controlErr != nil {
		s.Diff, s.Changed = r, !r.Equal || exitsDiffer
		return controlStopped(controlErr)
	}
	plain := r
	baseBranchPeak := scenarioDisks.peakBytes()
	if o.Control == ControlAuto && !r.Equal && (s.Base.OK || s.Branch.OK) {
		plainEqual = false
		fail := func(err error) error {
			s.Diff = plain
			if s.Diff != nil && s.Diff.Cost != nil {
				s.Diff.Cost.PeakDiskBytes = max(baseBranchPeak, s.Diff.Cost.TotalDiskBytes)
			}
			s.Changed = true
			return err
		}

		fStart := time.Now()
		m, ferr := p.forkBuildOf(ctx, snap, f.control)
		if ferr != nil {
			return fail(ferr)
		}
		out.forkMS += time.Since(fStart).Milliseconds()
		out.recordFork(m, cr.disks)
		scenarioDisks.set(m.Name, m.DiskBytes)
		s.Forks = append(s.Forks, f.control)
		cStart := time.Now()
		controlRun()
		runMS += time.Since(cStart).Milliseconds()
		recordRunCost(s.Control)
		if controlErr != nil {
			return fail(controlStopped(controlErr))
		}
		preparedForks[f.control] = controlDump
		if s.controlUnusable() {
			out.verdict = unreliableControl(s.Base, s.Control)
			return fail(nil)
		}
		diffStart = time.Now()
		if r, err = p.compareCheckControl(ctx, cachedBB, f.base, f.branch, f.control, prepared, preparedForks, cr.cache); err != nil {
			return fail(err)
		}
		out.took = time.Since(diffStart)
		diffMS += out.took.Milliseconds()
	}
	switch {
	case !s.Base.OK && !s.Branch.OK:
		out.verdict = bothFailed(s.Name, s.Base, s.Branch)
	case s.controlUnusable() && (!r.Equal || exitsDiffer):
		out.verdict = unreliableControl(s.Base, s.Control)
	default:
		out.warnings = outcomeWarnings(s)
		r.Warnings = append(r.Warnings, out.warnings...)
		if r.Equal && exitsDiffer {
			r.Warnings = append(r.Warnings, fmt.Sprintf("the app did the same on both sides, but the scenario ended differently (base: %s, branch: %s)", outcomeText(s.Base), outcomeText(s.Branch)))
		}
	}
	s.Diff = r
	if s.Diff != nil && s.Diff.Cost != nil {
		s.Diff.Cost.PeakDiskBytes = max(scenarioDisks.peakBytes(), s.Diff.Cost.TotalDiskBytes)
	}
	s.Changed = !r.Equal || exitsDiffer
	if s.Control != nil && !s.controlUnusable() {
		s.ControlChangedOutcome = (!plainEqual || exitsDiffer) && !s.Changed
	}
	if cr.stillSkipped && out.verdict == nil {
		s.StillClock = &StillClock{Reason: ClockStepSet}
	}
	if still != nil && out.verdict == nil {
		var uncontrolled func() (*diff.Report, error)
		if always {
			uncontrolled = func() (*diff.Report, error) {
				r, _, _, err := p.compareCheck(ctx, f.base, f.branch, "", prepared, preparedForks, cr.cache, false, false)
				return r, err
			}
		}
		return p.addStillClock(still, s, out, &runMS, &diffMS, uncontrolled, plain, r)
	}
	return nil
}

func controlStopped(err error) error {
	e := checkError(err)
	return &Error{Code: e.Code, Message: "the control run of the base code failed: " + e.Message}
}

func checkError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return &Error{Code: e.Code, Message: err.Error()}
	}
	return &Error{Code: ErrUnknown, Message: err.Error()}
}

func (p *Project) forkBuildOf(ctx context.Context, build *SnapshotMeta, name string) (*ForkMeta, error) {
	unlock, err := p.lockSnapshot(ctx, build.Name, false)
	if err != nil {
		return nil, err
	}
	defer unlock()
	b, _, err := p.snapshotBuild(build.Name, build.CreatedAt)
	if err != nil {
		return nil, err
	}
	return p.forkSnapshot(b, name)
}

func sameCheckout(a, b string) bool {
	ai, aerr := os.Stat(a)
	bi, berr := os.Stat(b)
	return aerr == nil && berr == nil && os.SameFile(ai, bi)
}

func firstError(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
func (p *Project) dropFork(name string) error {
	if err := p.RemoveFork(name); err != nil && !FilesLeft(err) {
		return err
	}
	return nil
}
