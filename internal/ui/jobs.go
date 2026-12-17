package ui

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/localhttp"
	"github.com/LynnfiniteOrg/doppel/internal/proc"
)

const (
	jobRunning   = "running"
	jobBodyLimit = 1 << 20
)

type Job struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	Label      string     `json:"label"`
	Args       []string   `json:"args,omitempty"`
	Status     string     `json:"status"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	DurationMS int64      `json:"duration_ms"`
	ExitCode   int        `json:"exit_code"`
	Result     any        `json:"result,omitempty"`
	Output     string     `json:"output,omitempty"`
	Error      string     `json:"error,omitempty"`
}

type runningJob struct {
	job       Job
	rawResult json.RawMessage
	cancel    func()
}

type jobManager struct {
	app     *app
	mu      sync.Mutex
	order   []string
	jobs    map[string]*runningJob
	closing bool
	wg      sync.WaitGroup
	hub     *localhttp.SSEHub
}

func newJobManager(a *app) *jobManager {
	return &jobManager{app: a, jobs: map[string]*runningJob{}, hub: localhttp.NewSSEHub(32, false)}
}

func (m *jobManager) list() []Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Job, 0, len(m.order))
	for _, id := range slices.Backward(m.order) {
		if rj, ok := m.jobs[id]; ok {
			out = append(out, rj.job)
		}
	}
	return out
}

func (m *jobManager) notifyStateChanged() {
	m.hub.Broadcast("state_changed", map[string]any{"at": time.Now().UTC()})
}

func (m *jobManager) handleEvents(w http.ResponseWriter, r *http.Request) {
	m.hub.Serve(w, r, func() []byte { return []byte("event: connected\ndata: {}\n\n") }, true, func(w http.ResponseWriter) {
		localhttp.Error(w, http.StatusInternalServerError, "streaming unsupported")
	})
}

func newJobID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (m *jobManager) register(rj *runningJob) bool {
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return false
	}
	m.jobs[rj.job.ID] = rj
	m.order = append(m.order, rj.job.ID)
	finished := func(id string) bool { j, ok := m.jobs[id]; return ok && j.job.Status != jobRunning }
	if idx := slices.IndexFunc(m.order, finished); len(m.order) > 50 && idx >= 0 {
		delete(m.jobs, m.order[idx])
		m.order = slices.Delete(m.order, idx, idx+1)
	}
	snapshot := rj.job
	m.wg.Add(1)
	m.mu.Unlock()
	m.hub.Broadcast("job_update", snapshot)
	return true
}

func (m *jobManager) runJob(kind, label string, args []string, body func(ctx context.Context, id string)) (Job, bool) {
	ctx, cancel := context.WithCancel(context.Background())
	j := Job{ID: newJobID(), Kind: kind, Label: label, Args: args, Status: jobRunning, StartedAt: time.Now().UTC()}
	if !m.register(&runningJob{job: j, cancel: cancel}) {
		cancel()
		return Job{}, false
	}
	go func() {
		defer m.wg.Done()
		defer cancel()
		body(ctx, j.ID)
	}()
	return j, true
}

func (a *app) cli(ctx context.Context, args ...string) (int, []byte, error) {
	return a.jobs.execCLI(ctx, append([]string{"--config=" + a.configPath, "--store=" + a.store, "--json"}, args...))
}

func (m *jobManager) execCLI(ctx context.Context, args []string) (int, []byte, error) {
	tmp, err := os.CreateTemp("", "doppel-ui-job-*.log")
	if err != nil {
		return 2, nil, err
	}
	defer os.Remove(tmp.Name())
	p, err := proc.Start(append([]string{m.app.binary}, args...), m.app.configDir, os.Environ(), tmp, nil)
	if err != nil {
		_ = tmp.Close()
		return 2, nil, err
	}
	waitDone, cancelDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(cancelDone)
		select {
		case <-ctx.Done():
			p.Stop(2 * time.Second)
		case <-waitDone:
		}
	}()
	code, waitErr := p.Wait()
	close(waitDone)
	<-cancelDone
	p.Stop(0)
	_ = tmp.Close()
	out, _ := os.ReadFile(tmp.Name())
	return code, out, waitErr
}

func (m *jobManager) rawResult(id string) (string, json.RawMessage, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rj, ok := m.jobs[id]
	if !ok || len(rj.rawResult) == 0 {
		return "", nil, false
	}
	return rj.job.Kind, bytes.Clone(rj.rawResult), true
}

func extractJSONPayload(out []byte) (any, json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(out)
	for _, src := range [][]byte{trimmed, trimmed[max(0, bytes.IndexByte(trimmed, '{')):]} {
		var parsed any
		if len(src) > 0 && decodeJSONWithNumbers(bytes.NewReader(src), &parsed) == nil {
			return parsed, bytes.Clone(src), true
		}
	}
	return nil, nil, false
}

func (m *jobManager) finishCLIJob(id string, ctx context.Context, code int, out []byte, runErr error) {
	now := time.Now().UTC()
	m.mu.Lock()
	rj, ok := m.jobs[id]
	if !ok {
		m.mu.Unlock()
		return
	}
	j := &rj.job
	j.FinishedAt, j.DurationMS, j.ExitCode = &now, now.Sub(j.StartedAt).Milliseconds(), code
	if parsed, raw, ok := extractJSONPayload(out); ok {
		j.Result, rj.rawResult = parsed, raw
		obj, _ := parsed.(map[string]any)
		eobj, _ := obj["error"].(map[string]any)
		j.Error, _ = eobj["message"].(string)
	} else {
		j.Output = string(bytes.TrimSpace(out))
	}
	switch {
	case ctx.Err() != nil:
		j.Status = "cancelled"
		j.Error = cmpOr(j.Error, "cancelled")
	case code == 0:
		j.Status = "done"
	case code == 1 && (j.Kind == "diff" || j.Kind == "check"):
		j.Status = "changed"
	default:
		j.Status = "failed"
		if j.Error == "" && runErr != nil {
			j.Error = runErr.Error()
		}
	}
	snapshot := *j
	m.mu.Unlock()
	m.hub.Broadcast("job_update", snapshot)
	m.notifyStateChanged()
}

func cmpOr(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

func (m *jobManager) cancel(id string) bool {
	m.mu.Lock()
	var fn func()
	if rj, ok := m.jobs[id]; ok && rj.job.Status == jobRunning {
		fn = rj.cancel
	}
	m.mu.Unlock()
	if fn != nil {
		fn()
	}
	return fn != nil
}

func (m *jobManager) stopAll(timeout time.Duration) {
	m.hub.Close()
	m.mu.Lock()
	m.closing = true
	var cancels []func()
	for _, rj := range m.jobs {
		if rj.job.Status == jobRunning && rj.cancel != nil {
			cancels = append(cancels, rj.cancel)
		}
	}
	m.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

func respondJob(w http.ResponseWriter, j Job, ok bool) error {
	if !ok {
		return httpErr(http.StatusServiceUnavailable, "ui server is shutting down")
	}
	localhttp.JSON(w, http.StatusAccepted, j)
	return nil
}

type cliArgs struct {
	args []string
	err  error
}

func newArgs(args ...string) *cliArgs { return &cliArgs{args: args} }

func (c *cliArgs) require(ok bool, msg string) {
	if c.err == nil && !ok {
		c.err = errors.New(msg)
	}
}

func (c *cliArgs) add(when bool, arg string) {
	if when {
		c.args = append(c.args, arg)
	}
}

func (c *cliArgs) flag(name, val, msg string) {
	c.require(!strings.HasPrefix(val, "-"), msg)
	c.add(val != "", name+val)
}

func (c *cliArgs) entity(name, val, msg string) {
	c.require(val == "" || isValidEntityName(val), msg)
	c.add(val != "", name+val)
}

func (c *cliArgs) labeled(label string) (string, []string, error) { return label, c.args, c.err }

func jobHandler[T any](a *app, kind string, build func(a *app, req T) (string, []string, error)) http.HandlerFunc {
	return api(func(w http.ResponseWriter, r *http.Request) error {
		req, err := decodeJSON[T](w, r, jobBodyLimit)
		if err != nil {
			return err
		}
		label, args, err := build(a, req)
		if err != nil {
			return asHTTP(http.StatusBadRequest, err)
		}
		j, started := a.jobs.runJob(kind, label, args, func(ctx context.Context, id string) {
			code, out, err := a.cli(ctx, args...)
			a.jobs.finishCLIJob(id, ctx, code, out, err)
		})
		return respondJob(w, j, started)
	})
}

type snapshotReq struct {
	Name    string `json:"name"`
	Replace bool   `json:"replace"`
	Record  bool   `json:"record"`
}

func buildSnapshot(_ *app, req snapshotReq) (string, []string, error) {
	name := cmpOr(strings.TrimSpace(req.Name), "base")
	c := newArgs("snapshot", name)
	c.require(isValidEntityName(name), "invalid snapshot name")
	c.add(req.Replace, "--replace")
	c.add(req.Record, "--record")
	return c.labeled("snapshot " + name)
}

type forkReq struct {
	Snapshot string `json:"snapshot"`
	Fork     string `json:"fork"`
}

func buildFork(_ *app, req forkReq) (string, []string, error) {
	c := newArgs("fork", req.Snapshot, req.Fork)
	c.require(isValidEntityName(req.Snapshot) && isValidEntityName(req.Fork), "valid snapshot and fork names are required")
	return c.labeled("fork " + req.Snapshot + " into " + req.Fork)
}

type runReq struct {
	Fork     string `json:"fork"`
	Scenario string `json:"scenario"`
	Code     string `json:"code"`
}

func buildRun(_ *app, req runReq) (string, []string, error) {
	c := newArgs("run", req.Fork)
	c.require(isValidEntityName(req.Fork), "valid fork name is required")
	c.flag("--scenario=", req.Scenario, "invalid scenario name")
	c.flag("--code=", req.Code, "invalid code path")
	if req.Scenario != "" {
		return c.labeled("run " + req.Fork + " (" + req.Scenario + ")")
	}
	return c.labeled("run " + req.Fork)
}

type diffReq struct {
	A       string `json:"a"`
	B       string `json:"b"`
	Control string `json:"control"`
	Expect  string `json:"expect"`
}

func buildDiff(_ *app, req diffReq) (string, []string, error) {
	c := newArgs("diff", req.A, req.B)
	c.require(isValidEntityName(req.A) && isValidEntityName(req.B), "valid fork names a and b are required")
	c.entity("--control=", req.Control, "invalid control fork name")
	c.flag("--expect=", req.Expect, "invalid expect path")
	return c.labeled("diff " + req.A + " vs " + req.B)
}

type checkReq struct {
	Code       string   `json:"code"`
	Base       string   `json:"base"`
	Snapshot   string   `json:"snapshot"`
	Scenarios  []string `json:"scenarios"`
	Parallel   int      `json:"parallel"`
	Control    string   `json:"control"`
	Expect     string   `json:"expect"`
	Keep       bool     `json:"keep"`
	AllowStale bool     `json:"allow_stale"`
}

func buildCheck(a *app, req checkReq) (string, []string, error) {
	codeDir := cmpOr(strings.TrimSpace(req.Code), a.configDir)
	c := newArgs("check")
	c.flag("--code=", codeDir, "invalid code path")
	c.flag("--base=", req.Base, "invalid base path")
	c.entity("--snapshot=", req.Snapshot, "invalid snapshot name")
	for _, s := range req.Scenarios {
		c.flag("--scenario=", strings.TrimSpace(s), "invalid scenario name")
	}
	c.add(req.Parallel > 0, "--parallel="+strconv.Itoa(req.Parallel))
	c.require(slices.Contains([]string{"", "off", "auto", "always"}, req.Control), "control must be off, auto, or always")
	c.add(req.Control == "auto" || req.Control == "always", "--control="+req.Control)
	c.flag("--expect=", req.Expect, "invalid expect path")
	c.add(req.Keep, "--keep")
	c.add(req.AllowStale, "--allow-stale")
	if len(req.Scenarios) > 0 {
		return c.labeled("check " + filepath.Base(codeDir) + " (" + strings.Join(req.Scenarios, ", ") + ")")
	}
	return c.labeled("check " + filepath.Base(codeDir))
}

type rmReq struct {
	Snapshot string   `json:"snapshot"`
	Forks    []string `json:"forks"`
}

func buildRM(_ *app, req rmReq) (string, []string, error) {
	switch {
	case req.Snapshot != "":
		c := newArgs("rm", "--snapshot="+req.Snapshot)
		c.require(isValidEntityName(req.Snapshot), "invalid snapshot name")
		return c.labeled("delete snapshot " + req.Snapshot)
	case len(req.Forks) > 0:
		c := newArgs(append([]string{"rm"}, req.Forks...)...)
		c.require(!slices.ContainsFunc(req.Forks, func(fk string) bool { return !isValidEntityName(fk) }), "invalid fork name")
		return c.labeled("delete " + strings.Join(req.Forks, ", "))
	}
	return "", nil, errors.New("pass snapshot or forks")
}

type pruneReq struct {
	OlderThan string `json:"older_than"`
	DryRun    bool   `json:"dry_run"`
}

func buildPrune(_ *app, req pruneReq) (string, []string, error) {
	older := cmpOr(strings.TrimSpace(req.OlderThan), "7d")
	c := newArgs("prune")
	c.flag("--older-than=", older, "invalid duration")
	c.add(req.DryRun, "--dry-run")
	if req.DryRun {
		return c.labeled("prune older than " + older + " (dry run)")
	}
	return c.labeled("prune older than " + older)
}

func (a *app) handleJobCancel(w http.ResponseWriter, r *http.Request) error {
	req, err := decodeJSON[struct {
		ID string `json:"id"`
	}](w, r, jobBodyLimit)
	if err != nil {
		return err
	}
	return sendJSON(w, map[string]any{"cancelled": a.jobs.cancel(req.ID)})
}

func (a *app) handleScenarioTest(w http.ResponseWriter, r *http.Request) error {
	req, err := decodeJSON[struct {
		Scenario string `json:"scenario"`
		Snapshot string `json:"snapshot"`
		Keep     bool   `json:"keep"`
	}](w, r, jobBodyLimit)
	if err != nil {
		return err
	}
	scName, snap := strings.TrimSpace(req.Scenario), cmpOr(strings.TrimSpace(req.Snapshot), "base")
	if !isValidScenarioName(scName) {
		return httpErr(http.StatusBadRequest, "valid scenario name is required")
	}
	if !isValidEntityName(snap) {
		return httpErr(http.StatusBadRequest, "invalid snapshot name")
	}
	j, started := a.jobs.runJob("scenario_test", "test scenario "+scName, nil, func(ctx context.Context, id string) {
		a.runScenarioTest(ctx, id, scName, snap, req.Keep)
	})
	return respondJob(w, j, started)
}

func (a *app) ensureSnapshot(ctx context.Context, snap string) (int, []byte, error) {
	a.snapMu.Lock()
	defer a.snapMu.Unlock()
	if _, err := os.Stat(filepath.Join(a.store, "snapshots", snap, "snapshot.json")); os.IsNotExist(err) {
		return a.cli(ctx, "snapshot", snap)
	}
	return 0, nil, nil
}

func (a *app) runScenarioTest(ctx context.Context, id, scName, snap string, keep bool) {
	forkName := "ui-test-" + id
	code, out, err := a.ensureSnapshot(ctx, snap)
	if code == 0 {
		code, out, err = a.cli(ctx, "fork", snap, forkName)
	}
	if code != 0 {
		a.jobs.finishCLIJob(id, ctx, code, out, err)
		return
	}
	if !keep {
		defer func() {
			rmCtx, rmCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer rmCancel()
			_, _, _ = a.cli(rmCtx, "rm", forkName)
			a.jobs.notifyStateChanged()
		}()
	}
	runCode, runOut, runErr := a.cli(ctx, "run", forkName, "--scenario="+scName)
	parsed, _, _ := extractJSONPayload(runOut)
	runParsed, _ := parsed.(map[string]any)
	calls, logs, _ := a.runArtifacts(runRelDir(forkName, 1), false)
	payload := map[string]any{"fork": forkName, "kept": keep, "scenario": scName, "snapshot": snap, "run": runParsed, "calls": calls, "logs": logs}
	if eobj, ok := runParsed["error"].(map[string]any); ok {
		payload["error"] = eobj
	}
	encoded, _ := json.Marshal(payload)
	if runCode == 0 {
		runErr = nil
	}
	a.jobs.finishCLIJob(id, ctx, runCode, encoded, runErr)
}
