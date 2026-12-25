package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/appidle"
	"github.com/LynnfiniteOrg/doppel/internal/clock"
	"github.com/LynnfiniteOrg/doppel/internal/clone"
	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/envvars"
	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
	"github.com/LynnfiniteOrg/doppel/internal/outbound"
	"github.com/LynnfiniteOrg/doppel/internal/ownfile"
	"github.com/LynnfiniteOrg/doppel/internal/proxy"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/state"
	"github.com/LynnfiniteOrg/doppel/internal/state/adapters"
)

func normalizeAddresses(rec *record.Recorder, app string, fakeAddresses [][2]string) {
	rec.Normalize(app, "doppel-app")
	for _, a := range fakeAddresses {
		rec.Normalize(a[0], a[1])
	}
}

func routeFakes(out *outbound.Proxy, fk *fakes.Set) {
	for _, r := range fk.Routes() {
		out.Route(r[0], r[1])
	}
}

func prepareAppHost(c *config.Config, out *outbound.Proxy) error {
	if c.App.Host == "" {
		return nil
	}
	return out.AppHost(c.App.Host)
}

func appHostVars(c *config.Config) map[string]string {
	if c.App.Host == "" {
		return nil
	}
	return map[string]string{envvars.AppPublicURL: "http://" + c.App.Host}
}

func connectAppHost(c *config.Config, out *outbound.Proxy, vars map[string]string, transport *http.Transport) (map[string]string, http.RoundTripper) {
	if c.App.Host == "" {
		return vars, transport
	}
	out.ReachApp(func(ctx context.Context) (net.Conn, error) { return transport.DialContext(ctx, "tcp", "") })
	appVars := maps.Clone(vars)
	maps.Copy(appVars, out.AppEnv())
	return appVars, withHost{transport, c.App.Host}
}

func recordingProxy(c *config.Config, prefix, target string, transport http.RoundTripper, rec *record.Recorder, act *record.Activity, gate *record.Gate, requests *record.Requests, mon *appidle.Monitor) *proxy.Proxy {
	px := proxy.New(prefix, target, transport, rec, act, gate)
	px.NumberRequests(requests)
	if c.App.Host != "" {
		px.SetHost(c.App.Host)
	}
	px.SetIdle(mon, c.App.Idle.Timeout.Duration, c.App.Idle.Waits())
	if c.App.Idle.Waits() {
		act.SetSettle(px.SettleDirect)
	}
	return px
}

func controlSocket(appVars map[string]string, announce bool) (*appidle.Monitor, map[string]string, error) {
	mon, err := appidle.Listen()
	if err != nil {
		return nil, nil, err
	}
	appVars = maps.Clone(appVars)
	appVars[envvars.Control] = mon.Addr()
	if announce {
		dir, err := mon.AnnounceDir()
		if err != nil {
			mon.Close()
			return nil, nil, err
		}
		appVars[envvars.ControlDir] = dir
	}
	return mon, appVars, nil
}

type withHost struct {
	rt   http.RoundTripper
	host string
}

func (h withHost) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Host = h.host
	return h.rt.RoundTrip(r)
}

func normalizePath(rec *record.Recorder, dir, name string) {
	rec.Normalize(dir, name)
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
		rec.Normalize(real, name)
	}
}

type RunTimings struct {
	WaitMS     int64 `json:"wait_ms"`
	StateMS    int64 `json:"state_ms"`
	SetupMS    int64 `json:"setup_ms"`
	AppStartMS int64 `json:"app_start_ms"`
	ScenarioMS int64 `json:"scenario_ms"`
	SettleMS   int64 `json:"settle_ms"`
	TeardownMS int64 `json:"teardown_ms"`
}

type RunCost struct {
	CloneMethod     clone.Method `json:"clone_method"`
	Pooled          bool         `json:"pooled,omitempty"`
	DiskBeforeBytes int64        `json:"disk_before_bytes"`
	DiskAfterBytes  int64        `json:"disk_after_bytes"`
	DiskDeltaBytes  int64        `json:"disk_delta_bytes"`
	PeakDiskBytes   int64        `json:"peak_disk_bytes"`
	Timings         RunTimings   `json:"timings"`
}

type RunResult struct {
	Stale       inputs.Staleness `json:"stale"`
	StaleInputs []inputs.Change  `json:"stale_inputs,omitempty"`
	Fork        string           `json:"fork"`
	Run         int              `json:"run"`
	Scenario    string           `json:"scenario"`
	CodeDir     string           `json:"code_dir"`

	OK       bool `json:"ok"`
	ExitCode int  `json:"exit_code"`

	ExpectedExitCode int `json:"expected_exit_code,omitempty"`

	DurationMS int64          `json:"duration_ms"`
	Calls      map[string]int `json:"calls"`

	BlockedHosts []string       `json:"blocked_hosts"`
	BlockedCalls map[string]int `json:"-"`

	Output string `json:"output"`

	AppPID int `json:"app_pid"`

	Stray     int       `json:"stray_requests"`
	AppExited bool      `json:"app_exited_early"`
	Dir       string    `json:"dir"`
	StartedAt time.Time `json:"started_at"`

	Error string `json:"error,omitempty"`

	Cost *RunCost `json:"cost,omitempty"`

	turnWait time.Duration
	Coverage *Coverage `json:"coverage,omitempty"`

	Warnings []string `json:"warnings,omitempty"`

	OutsideLinks    []string `json:"outside_links,omitempty"`
	UnlistedFolders []string `json:"unlisted_folders,omitempty"`

	ticks     int64
	step      time.Duration
	unmatched []string
	refused   string
	expired   string
	replayed  bool
}

type preparedFork struct {
	keep      bool
	ok        bool
	runs      int
	createdAt time.Time
	tables    []state.Table
	changes   diff.Changes
	calls     []record.Call
	callsOK   bool
}

func (f preparedFork) matches(fork *ForkMeta, snap *SnapshotMeta, prepared *preparedSnapshot) bool {
	return f.ok && fork.CreatedAt.Equal(f.createdAt) && fork.Runs == f.runs && fork.FailedRuns == 0 &&
		(f.changes == nil || prepared.matches(snap))
}

type RunOptions struct {
	Scenario          string
	Code              string
	MaxConcurrentRuns *int
	holdClock         bool
}

func (p *Project) Run(ctx context.Context, forkName, scenarioName, codeDir string) (*RunResult, error) {
	return p.RunWithOptions(ctx, forkName, RunOptions{Scenario: scenarioName, Code: codeDir})
}

func (p *Project) RunWithOptions(ctx context.Context, forkName string, opts RunOptions) (*RunResult, error) {
	return p.runCoordinated(ctx, forkName, opts, nil, nil, nil)
}

func (p *Project) codeConfig(codeDir string) (*config.Config, error) {
	if codeDir == "" {
		return p.Config, nil
	}
	c, err := config.Load(filepath.Join(codeDir, p.ConfigFile))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errorf(ErrConfigNotFound, "%v; --code and --base each need %s in the checkout root. Copy the config and its referenced scripts into %s", err, p.ConfigFile, codeDir)
		}
		return nil, errorf(ErrConfigInvalid, "%v", err)
	}
	return c, nil
}

func (p *Project) runCoordinated(ctx context.Context, forkName string, opts RunOptions, co *checkout, capture *preparedFork, hooks *diskHooks) (*RunResult, error) {
	return p.runCoordinatedCached(ctx, forkName, opts, co, capture, hooks, nil)
}

func (p *Project) runCoordinatedCached(ctx context.Context, forkName string, opts RunOptions, co *checkout, capture *preparedFork, hooks *diskHooks, cache *preparedSnapshot) (*RunResult, error) {
	maxRuns, err := p.ResolveMaxConcurrentRuns(opts.MaxConcurrentRuns)
	if err != nil {
		return nil, err
	}
	var fork *ForkMeta
	var snap SnapshotMeta
	load := func() (err error) {
		if fork, err = p.LoadFork(forkName); err != nil {
			return err
		}
		snap = SnapshotMeta{}
		if err := readJSON(filepath.Join(fork.Path, "snapshot.json"), &snap); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return errorf(ErrForkNotFound, "no fork named %q", forkName)
			}
			return err
		}
		return nil
	}
	if err := load(); err != nil {
		return nil, err
	}
	c, err := p.codeConfig(opts.Code)
	if err != nil {
		return nil, err
	}
	if co != nil && !co.setup && c.Run.NeedsCheckoutLock() {
		return nil, errorf(ErrConfigInvalid, "run.setup now needs exclusive use of %s, rerun check", c.Dir)
	}
	matches := func() error {
		if c.State.Type != snap.State.Type {
			return errorf(ErrStateMismatch, "fork %q holds %s state but %s expects %s", forkName, snap.State.Type, filepath.Join(c.Dir, p.ConfigFile), c.State.Type)
		}
		return nil
	}
	if err := matches(); err != nil {
		return nil, err
	}
	scenarioName := opts.Scenario
	if scenarioName == "" {
		if scenarioName, err = c.DefaultScenario(); err != nil {
			return nil, errorf(ErrScenarioRequired, "%v", err)
		}
	}
	scenario, ok := c.Scenarios[scenarioName]
	if !ok {
		return nil, errorf(ErrScenarioNotFound, "%s has no scenario named %q", filepath.Join(c.Dir, p.ConfigFile), scenarioName)
	}
	var t *ticket
	var slotWait time.Duration
	if maxRuns == 0 {
		t = co.join()
		defer t.leave()
	} else {
		var releaseSlot func()
		releaseSlot, slotWait, err = p.acquireRunSlot(ctx, maxRuns)
		if err != nil {
			return nil, err
		}
		defer releaseSlot()
	}
	l, err := p.lockFork(forkName, true)
	if err != nil {
		return nil, err
	}
	defer l.unlock()
	if err := load(); err != nil {
		return nil, err
	}
	if err := matches(); err != nil {
		return nil, err
	}
	if t == nil {
		t = co.join()
		defer t.leave()
	}
	runs, err := p.runDirs(forkName)
	if err != nil {
		return nil, err
	}
	what, remedy := fmt.Sprintf("fork %q can't run", forkName), "Delete the fork and make a new one. If the link comes from snapshot.setup, change that to copy the data first."
	if len(runs) > 0 {
		if err := prepareForkFiles(fork.Path, snap.State, what, remedy); err != nil {
			return nil, err
		}
	}
	beforeBytes, links := dirBytesAndLinks(fork.Path)
	if err := checkForkLinks(fork.Path, links, snap.State, what, remedy); err != nil {
		return nil, err
	}
	n := 1
	for _, run := range runs {
		if number, err := strconv.Atoi(filepath.Base(run)); err == nil {
			n = max(n, number+1)
		}
	}
	dir := filepath.Join(fork.Path, "runs", fmt.Sprintf("%04d", n))
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return nil, err
	}
	if err := ownfile.Check(dir); err != nil {
		return nil, errorf(ErrOutsideLink, "fork %q can't run: %v. Delete the fork and make a new one.", forkName, err)
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return nil, fmt.Errorf("make a folder for the run: %w", err)
	}
	res := &RunResult{
		Fork:         forkName,
		Run:          n,
		Scenario:     scenarioName,
		CodeDir:      c.Dir,
		Dir:          dir,
		StartedAt:    time.Now().UTC(),
		Calls:        map[string]int{},
		BlockedHosts: []string{},
		Cost: &RunCost{
			CloneMethod:     fork.Method,
			Pooled:          fork.Pooled,
			DiskBeforeBytes: beforeBytes,
			Timings:         RunTimings{WaitMS: slotWait.Milliseconds()},
		},
	}
	res.Stale, res.StaleInputs = p.staleness(snap.Inputs)
	if res.Stale == inputs.Stale {
		res.Warnings = append(res.Warnings, staleWarning(fork.Snapshot, res.StaleInputs))
	}
	start := time.Now()
	marker := filepath.Join(dir, "active.json")
	hostPID, _ := strconv.Atoi(os.Getenv("DOPPEL_INTERNAL_HOST_PID"))
	active := ActiveRun{SchemaVersion: HistoryVersion, PID: os.Getpid(), Container: os.Getenv("DOPPEL_INTERNAL_CONTAINER") == "1", HostPID: hostPID, RunResult: *res}
	if err := writeJSON(marker, active); err != nil {
		res.Warnings = append(res.Warnings, "record active run marker: "+err.Error())
	}
	defer os.Remove(marker)
	err = p.run(ctx, c, snap, fork, scenario, opts.holdClock, n, res, t, capture, hooks, cache, co.nodeFlush(scenarioName))
	_ = os.Remove(marker)
	res.DurationMS = time.Since(start).Milliseconds()
	if p.isEphemeral(forkName) {
		res.Dir = filepath.Join(p.forksRoot(), forkName, "runs", filepath.Base(dir))
	}
	afterBytes, links := dirBytesAndLinks(fork.Path)
	res.noteLinks(fork.Path, links)
	res.Cost.DiskAfterBytes = afterBytes
	res.Cost.DiskDeltaBytes = afterBytes - beforeBytes
	res.Cost.PeakDiskBytes = max(res.Cost.PeakDiskBytes, beforeBytes, afterBytes)
	if hooks != nil {
		hooks.sample(forkName, afterBytes, 0)
	}
	res.Warnings = append(res.Warnings, p.shimWarnings()...)
	if err != nil {
		res.Error = err.Error()
	}
	if herr := p.recordRun(res); herr != nil {
		res.Warnings = append(res.Warnings, runHistoryWarning(herr))
	}
	reportPath := filepath.Join(dir, "run.json")
	_, statErr := os.Lstat(reportPath)
	werr := writeJSON(reportPath, res)
	if err == nil {
		err = werr
	}
	if errors.Is(statErr, os.ErrNotExist) && werr == nil {
		fork.DiskBytes = afterBytes + dirBytes(reportPath)
	} else {
		fork.DiskBytes = dirBytes(fork.Path)
	}
	if fork.InitialDiskBytes == 0 {
		fork.InitialDiskBytes = beforeBytes
	}
	fork.DeltaBytes = fork.DiskBytes - fork.InitialDiskBytes
	persisted := *fork
	persisted.Path = ""
	persisted.Runs = 0
	persisted.FailedRuns = 0
	persisted.Stale = ""
	persisted.StaleInputs = nil
	if uerr := writeJSONAtomic(filepath.Join(fork.Path, "fork.json"), persisted); uerr != nil {
		res.Warnings = append(res.Warnings, "update fork metadata: "+uerr.Error())
	}
	return res, err
}

func (p *Project) run(ctx context.Context, c *config.Config, snap SnapshotMeta, fork *ForkMeta, scenario config.Scenario, holdClock bool, n int, res *RunResult, t *ticket, capture *preparedFork, hooks *diskHooks, cache *preparedSnapshot, nodeFlush func() bool) (err error) {
	base, err := runClockBase(c, snap, fork)
	if err != nil {
		return err
	}
	clk, err := newClock(c, base, holdClock, res.Dir)
	if err != nil {
		return err
	}
	defer func() {
		res.ticks, res.step = clk.Requests(), clk.Step()
		if cerr := saveForkClock(fork, clk); err == nil && cerr != nil {
			err = cerr
		}
		clk.Close()
	}()
	st, err := adapters.New(snap.State, p.stateEnv(c, clk))
	if err != nil {
		return err
	}
	stateLog, err := ownfile.Create(filepath.Join(res.Dir, "state.log"))
	if err != nil {
		return err
	}
	defer stateLog.Close()
	forkStateDir := filepath.Join(fork.Path, "state")
	if n > 1 {
		_ = os.Remove(filepath.Join(fork.Path, forkDeltaName))
	}
	first := n == 1 && len(c.Run.Setup) == 0
	sessionCtx, abort := context.WithCancelCause(ctx)
	defer abort(nil)
	startup := startRunState(sessionCtx, abort, st, forkStateDir, stateLog, res.Cost, c.App.StartWithState && first && cache != nil)
	running := startup.running
	if startup.ready == nil {
		if err := startup.wait(); err != nil {
			return err
		}
	}
	stopped := false
	defer func() {
		if !stopped && startup.wait() == nil {
			_ = running.Stop()
		}
	}()
	dumpBefore := func(ctx context.Context) ([]state.Table, error) {
		return dumpRunningBefore(ctx, snap.State.Type, st, running, forkStateDir)
	}
	var beforeTables []state.Table
	if first && capture == nil && tryDelta(&snap) {
		if base, current, ok := p.readDelta(ctx, &snap, st, forkStateDir); ok && len(diff.Compute(base, current)) == 0 {
			cache, _ = p.prepareSnapshot(ctx, &snap)
		}
	}
	fromSnapshot := first && cache.matches(&snap)
	if !fromSnapshot {
		if err := startup.wait(); err != nil {
			return err
		}
	}
	beforeOK := fromSnapshot
	if fromSnapshot {
		beforeTables = cache.tables
		if mode := sqliteWritebackMode(); capture != nil && snap.State.Type == "sqlite" && fork.Method == clone.Copy && !fork.Pooled &&
			fork.DiskBytes >= 16<<20 && !p.isEphemeral(fork.Name) && mode != writebackOff {
			defer startSQLiteWriteback(forkStateDir, snap.State.Databases, mode != writebackEager)()
		}
	}
	rec, err := record.CreateRun(filepath.Join(res.Dir, "calls.jsonl"))
	if err != nil {
		return err
	}
	runErr := p.runSession(sessionCtx, c, fork, startup, dumpBefore, clk, scenario, n, res, t, hooks, &beforeTables, &beforeOK, rec, nodeFlush)
	if runErr != nil {
		abort(runErr)
	}
	if err := startup.wait(); err != nil {
		return context.Cause(sessionCtx)
	}
	var afterTables []state.Table
	afterOK := false
	liveCapture := false
	var stopErr error
	stopped = true
	tdStart := time.Now()
	if runErr == nil {
		if ld, ok := running.(state.LiveDumper); ok {
			dumpCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			afterTables, afterOK, stopErr = ld.DumpAndStop(dumpCtx)
			cancel()
			liveCapture = afterOK
		} else {
			stopErr = running.Stop()
			if stopErr == nil && fromSnapshot && cache.deferred != nil {
				beforeTables, afterTables, afterOK = p.readDelta(ctx, &snap, st, forkStateDir)
				if !afterOK {
					var err error
					beforeTables, err = cache.full()
					beforeOK = err == nil
				}
			}
		}
		if stopErr == nil && !afterOK {
			if dumpAdapter, aerr := adapters.New(snap.State, nil); aerr == nil {
				var derr error
				afterTables, derr = dumpState(ctx, dumpAdapter, forkStateDir)
				afterOK = derr == nil
				if hasCode(derr, ErrOutsideLink) {
					return derr
				}
			}
		}
	} else {
		stopErr = running.Stop()
	}
	if res.Cost != nil {
		res.Cost.Timings.TeardownMS += time.Since(tdStart).Milliseconds()
	}
	if runErr != nil {
		return runErr
	}
	if stopErr != nil {
		return fmt.Errorf("stop state: %w", stopErr)
	}
	calls, cerr := rec.Load()
	if cerr == nil {
		cerr = checkCallCounts(calls, res.Calls)
	}
	callsOK := cerr == nil
	if cerr != nil {
		res.Warnings = append(res.Warnings, "load calls for coverage: "+cerr.Error())
	}
	res.unmatched = unmatchedReplays(calls)
	res.refused, res.expired = refusedRequests(calls), expiredLogin(calls)
	var changes diff.Changes
	res.Coverage, changes = coverageAndChanges(calls, fakes.ConfiguredServices(c.Fakes), beforeTables, afterTables, callsOK, beforeOK && afterOK)
	if n == 1 && afterOK && (capture == nil || capture.keep) {
		if fromSnapshot && beforeOK && (liveCapture || tryDelta(&snap)) {
			p.cacheForkDelta(ctx, &snap, fork, changes, nil)
		} else if liveCapture {
			p.cacheForkDelta(ctx, &snap, fork, nil, afterTables)
		}
	}
	if afterOK && capture != nil {
		*capture = preparedFork{ok: true, runs: n, createdAt: fork.CreatedAt, calls: calls, callsOK: callsOK}
		if fromSnapshot && beforeOK {
			capture.changes = changes
		} else {
			capture.tables = afterTables
		}
	}
	return nil
}

func dumpRunningBefore(ctx context.Context, stateType string, st state.State, running state.Running, dir string) ([]state.Table, error) {
	if _, isLive := running.(state.LiveDumper); !isLive && stateType == "sqlite" {
		if ro, ok := st.(state.ReadOnlyDumper); ok {
			return ro.DumpReadOnly(ctx, dir, io.Discard)
		}
	}
	return running.Dump(ctx)
}

func (p *Project) runSession(ctx context.Context, c *config.Config, fork *ForkMeta, startup *stateStartup, dumpBefore func(context.Context) ([]state.Table, error), clk *clock.Clock, scenario config.Scenario, n int, res *RunResult, t *ticket, hooks *diskHooks, beforeTables *[]state.Table, beforeOK *bool, rec *record.Recorder, nodeFlush func() bool) (err error) {
	running := startup.running
	var tdStart time.Time
	defer func() {
		if !tdStart.IsZero() && res.Cost != nil {
			res.Cost.Timings.TeardownMS += time.Since(tdStart).Milliseconds()
		}
	}()
	defer func() {
		res.Calls = rec.Counts()
		res.Stray = rec.Strays()
		res.Warnings = append(res.Warnings, rec.Warnings()...)
		rec.Close()
	}()
	out, err := outbound.Start(rec)
	if err != nil {
		return err
	}
	defer func() {
		out.Close()
		res.BlockedHosts, res.BlockedCalls = out.Hosts(), out.Calls()
	}()
	act := record.NewActivity()
	gate := record.NewGate()
	in := fakes.NewInbox(rec)
	fk, err := fakes.Start(c.Fakes, filepath.Join(fork.Path, "fakes"), clk.Now, rec, act, gate, false)
	if err != nil {
		return err
	}
	defer func() {
		if ferr := closeFakes(fk); err == nil && ferr != nil {
			err = ferr
		}
	}()
	if err := p.serveFakesTLS(c, out, fk, rec, res.Dir); err != nil {
		return err
	}
	routeFakes(out, fk)
	if err := prepareAppHost(c, out); err != nil {
		return err
	}
	filesDir := filepath.Join(fork.Path, files.Dir)
	if err := files.Prepare(filesDir, c.Files.Dirs); err != nil {
		return err
	}
	normalizePath(rec, filesDir, "${"+envvars.FilesDir+"}")
	vars := map[string]string{envvars.Fork: fork.Name, envvars.Run: strconv.Itoa(n), envvars.FilesDir: filesDir}
	removeTemp, err := privateTemp(vars, rec)
	if err != nil {
		return err
	}
	tempDir := vars["TMPDIR"]
	if hooks != nil {
		hooks.enterRun(fork.Name, fork.Path, tempDir)
	}
	defer func() {
		removeTemp()
		if hooks != nil {
			hooks.leaveRun(fork.Name)
		}
	}()
	sampled := false
	samplePeak := func() {
		forkBytes := dirBytes(fork.Path)
		tempBytes := dirBytes(tempDir)
		b := forkBytes + tempBytes
		if res.Cost != nil && b > res.Cost.PeakDiskBytes {
			res.Cost.PeakDiskBytes = b
		}
		sampled = true
		if hooks != nil {
			hooks.sample(fork.Name, forkBytes, tempBytes)
		}
	}
	defer func() {
		if !sampled {
			samplePeak()
		}
	}()
	maps.Copy(vars, out.Env())
	maps.Copy(vars, appHostVars(c))
	maps.Copy(vars, running.Env())
	maps.Copy(vars, fk.Env())

	if len(c.Run.Setup) > 0 {
		waitStart := time.Now()
		setupDone, err := t.setup(ctx)
		res.turnWait += time.Since(waitStart)
		if res.Cost != nil {
			res.Cost.Timings.WaitMS += time.Since(waitStart).Milliseconds()
		}
		if err != nil {
			return err
		}
		hooks.turn(fork.Name, true)
		setupStart := time.Now()
		err = p.runSetup(ctx, c, n, withSetupClock(vars, clk), res.Dir)
		setupDone()
		hooks.turn(fork.Name, false)
		if res.Cost != nil {
			res.Cost.Timings.SetupMS = time.Since(setupStart).Milliseconds()
		}
		if err != nil {
			return err
		}
		if err := prepareForkFiles(fork.Path, c.State, "after run.setup, the fork can't run", "Change run.setup to copy the data instead of linking to it."); err != nil {
			return err
		}
	}
	baselineTables, baselineDumped, err := p.saveBaseline(ctx, c, fork, dumpBefore)
	if err != nil {
		return err
	}
	if !*beforeOK {
		if baselineDumped {
			*beforeTables, *beforeOK = baselineTables, true
		} else if dumped, derr := dumpBefore(ctx); derr == nil {
			*beforeTables, *beforeOK = dumped, true
		}
	}
	waitStart := time.Now()
	appDone, err := t.app(ctx)
	res.turnWait += time.Since(waitStart)
	if res.Cost != nil {
		res.Cost.Timings.WaitMS += time.Since(waitStart).Milliseconds()
	}
	if err != nil {
		return err
	}
	defer appDone()
	hooks.turn(fork.Name, true)

	port, url, release, err := appURL()
	if err != nil {
		return err
	}
	defer release()
	socket, cleanup, err := appSocket()
	if err != nil {
		return err
	}
	defer cleanup()
	transport := appTransport(url, socket)
	appVars, toApp := connectAppHost(c, out, vars, transport)
	mon, appVars, err := controlSocket(appVars, c.App.Idle.Waits())
	if err != nil {
		return err
	}
	defer mon.Close()
	requests := record.NewRequests()
	if clk.Numbered() {
		requests.KeepPollsApart()
		fk.BeforeInbound(func() { clk.At(int64(requests.Next())) })
	}
	fk.SetApp(url, requests.Deliveries(toApp))
	normalizeAddresses(rec, strings.TrimPrefix(url, "http://"), fk.Addresses())
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer l.Close()
	token := make([]byte, 8)
	rand.Read(token)
	prefix := "/_doppel/" + hex.EncodeToString(token)
	scenarioVars := maps.Clone(vars)
	scenarioVars[envvars.AppURL] = "http://" + l.Addr().String() + prefix
	rec.Normalize(l.Addr().String()+prefix, "doppel-app")
	rec.Normalize(l.Addr().String(), "doppel-app")
	execute := func(ctx context.Context) error {
		return p.runScenario(ctx, c, scenario, fmt.Sprintf("run/%d/scenario", n), withClock(scenarioVars, clk), res)
	}
	if err := context.Cause(ctx); err != nil {
		return err
	}
	var early chan error
	if scenario.StartEarly {
		early = make(chan error, 1)
		go func() {
			err := execute(ctx)
			if err != nil {
				startup.abort(err)
			}
			early <- err
		}()
	}

	appStart := time.Now()
	a, err := p.startApp(ctx, c, fmt.Sprintf("run/%d/app", n), withClock(appVars, clk), filepath.Join(res.Dir, "app.log"), port, url, socket, requests)
	if res.Cost != nil {
		res.Cost.Timings.AppStartMS = time.Since(appStart).Milliseconds()
	}
	if err == nil {
		defer a.stop()
		defer transport.CloseIdleConnections()
		err = startup.wait()
		if err == nil {
			err = context.Cause(ctx)
		}
	}
	if err != nil {
		startup.abort(err)
		if early != nil {
			l.Close()
			<-early
			res.OK = false
		}
		return context.Cause(ctx)
	}
	res.AppPID = a.process.Pid()

	px := recordingProxy(c, prefix, a.url, clk.Transport(transport), rec, act, gate, requests, mon)
	if clk.Numbered() {
		px.SetClock(clk.Reach)
	}
	px.SetInbox(in)
	if pc, ok := running.(state.PredicateChecker); ok {
		px.SetPredicate(pc)
	}
	srv := &http.Server{Handler: px}
	go srv.Serve(l)
	defer srv.Close()

	scenStart := time.Now()
	if early != nil {
		err = <-early
	} else {
		err = execute(ctx)
	}
	if res.Cost != nil {
		res.Cost.Timings.ScenarioMS = time.Since(scenStart).Milliseconds()
	}
	if err != nil {
		samplePeak()
		return err
	}
	settleStart := time.Now()
	px.Settle("at the end of the run")
	if res.Cost != nil {
		res.Cost.Timings.SettleMS = time.Since(settleStart).Milliseconds()
		samplePeak()
	}
	tdStart = time.Now()
	if nodeFlush() {
		flushNodeCompileCache(mon)
	}
	select {
	case <-a.process.Done():

		res.AppExited = true
		res.OK = false
	default:
	}
	return nil
}

const baselineFile = "baseline.json"

func (p *Project) runSetup(ctx context.Context, c *config.Config, n int, vars map[string]string, dir string) error {
	for i, cmd := range c.Run.Setup {
		argv, env, err := p.command(c, cmd, fmt.Sprintf("run/%d/setup/%d", n, i), vars)
		if err != nil {
			return err
		}
		if err := runCommand(ctx, argv, c.Dir, env, filepath.Join(dir, fmt.Sprintf("setup-%d.log", i)), 30*time.Minute); err != nil {
			return errorf(ErrRunSetupFailed, "run setup: %v", err)
		}
	}
	return nil
}

func (p *Project) saveBaseline(ctx context.Context, c *config.Config, fork *ForkMeta, dump func(context.Context) ([]state.Table, error)) ([]state.Table, bool, error) {
	if len(c.Run.Setup) == 0 {
		return nil, false, nil
	}
	if _, err := os.Stat(filepath.Join(fork.Path, baselineFile)); err == nil {
		return nil, false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}
	tables, err := dump(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("read the state after setup: %w", err)
	}
	if err := writeJSON(filepath.Join(fork.Path, baselineFile), tables); err != nil {
		return nil, false, err
	}
	return tables, true, nil
}
