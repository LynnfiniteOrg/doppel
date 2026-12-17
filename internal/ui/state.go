package ui

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
	"github.com/LynnfiniteOrg/doppel/internal/lock"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/storeview"
)

const (
	callsLimit     = 32 << 20
	scanLimit      = 2000
	logUnavailable = "Log unavailable."
)

var (
	logNames = []string{"app", "scenario", "state"}
	skipDirs = map[string]bool{
		".git": true, ".doppel": true, "node_modules": true, "venv": true,
		".venv": true, "vendor": true, "__pycache__": true, ".cache": true,
	}
)

type ForkView struct {
	engine.ForkMeta
	Status string `json:"status"`
	PID    int    `json:"pid"`
}

type RunSummary struct {
	ID string `json:"id"`
	engine.RunResult
	Status   string `json:"status"`
	Retained bool   `json:"retained"`
	HasCalls bool   `json:"has_calls"`
}

type ComparisonSummary struct {
	ID string `json:"id"`
	engine.ComparisonHistory
}

type InputFileView struct {
	Path   string `json:"path"`
	Source string `json:"source"`
}

type State struct {
	GeneratedAt    time.Time             `json:"generated_at"`
	Project        string                `json:"project"`
	ConfigPath     string                `json:"config_path"`
	ConfigFile     string                `json:"config_file"`
	ConfigDir      string                `json:"config_dir"`
	ConfigRevision string                `json:"config_revision"`
	Store          string                `json:"store"`
	Config         *config.Config        `json:"config"`
	RawConfig      string                `json:"raw_config"`
	Snapshots      []engine.SnapshotMeta `json:"snapshots"`
	Forks          []ForkView            `json:"forks"`
	Runs           []RunSummary          `json:"runs"`
	Comparisons    []ComparisonSummary   `json:"comparisons"`
	Jobs           []Job                 `json:"jobs"`
	ProjectFiles   []string              `json:"project_files"`
	ExpectFiles    []string              `json:"expect_files"`
	InputFiles     []InputFileView       `json:"input_files"`
	Warnings       []string              `json:"warnings"`
}

type RunDetail struct {
	RunSummary
	Logs  map[string]string `json:"logs"`
	Calls []record.Call     `json:"calls"`
}

func contentRevision(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:16])
}

func runRelDir(fork string, run int) string {
	return filepath.Join("forks", fork, "runs", fmt.Sprintf("%04d", run))
}

func newRunSummary(r engine.RunResult, status string, retained, hasCalls bool) RunSummary {
	id := storeview.OpaqueID(12, r.Fork, strconv.Itoa(r.Run), r.StartedAt.UTC().Format(time.RFC3339Nano))
	return RunSummary{ID: id, RunResult: r, Status: status, Retained: retained, HasCalls: hasCalls}
}

func safeWriteAtomic(dir, rel string, data []byte, defaultPerm os.FileMode) error {
	clean := filepath.Clean(filepath.FromSlash(rel))
	if !filepath.IsLocal(clean) || clean == "." {
		return fmt.Errorf("path %q must stay inside project directory", rel)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()

	current := ""
	for _, part := range strings.Split(filepath.Dir(clean), string(filepath.Separator)) {
		if part == "." || part == "" {
			continue
		}
		current = filepath.Join(current, part)
		info, err := root.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			if err = root.Mkdir(current, 0o755); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("parent %q must be a real directory", current)
		}
	}

	perm := defaultPerm
	if info, err := root.Lstat(clean); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("target %q must be a regular file", rel)
		}
		perm = info.Mode().Perm()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	tok := make([]byte, 8)
	if _, err := rand.Read(tok); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(clean), "."+filepath.Base(clean)+".tmp-"+hex.EncodeToString(tok))
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return root.Rename(tmp, clean)
}

func (a *app) validateProjectJSONTarget(rel string) (string, error) {
	trimmed := strings.TrimSpace(rel)
	if trimmed == "" {
		return "", fmt.Errorf("file path is required")
	}
	cleanSlash := filepath.ToSlash(filepath.Clean(filepath.FromSlash(trimmed)))
	cleanOS := filepath.FromSlash(cleanSlash)
	if !filepath.IsLocal(cleanOS) || cleanSlash == "." {
		return "", fmt.Errorf("path %q must stay inside project directory", rel)
	}
	if !strings.HasSuffix(strings.ToLower(cleanSlash), ".json") {
		return "", fmt.Errorf("path %q must have a .json extension", rel)
	}
	for _, seg := range strings.Split(cleanSlash, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") {
			return "", fmt.Errorf("path %q must not reference hidden files or directories", rel)
		}
	}
	if strings.EqualFold(cleanSlash, filepath.ToSlash(a.configFile)) {
		return "", fmt.Errorf("path %q cannot overwrite the active project config", rel)
	}
	relToStore, err := filepath.Rel(a.store, filepath.Join(a.configDir, cleanOS))
	if err == nil && relToStore != ".." && !strings.HasPrefix(relToStore, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q cannot write inside the doppel store", rel)
	}
	return cleanSlash, nil
}

func classifyInputFiles(cfg *config.Config, files map[string]string) []InputFileView {
	sources := map[string]string{}
	mark := func(src string, names []string, clean bool) {
		for _, n := range names {
			if clean {
				n = filepath.ToSlash(filepath.Clean(n))
			}
			if _, ok := sources[n]; !ok {
				sources[n] = src
			}
		}
	}
	mark("lockfile", inputs.Lockfiles, false)
	for _, cmd := range append(slices.Clone(cfg.Snapshot.Setup), cfg.Snapshot.Seed...) {
		mark("setup arg", cmd, true)
	}
	mark("app arg", cfg.App.Command, true)
	out := make([]InputFileView, 0, len(files))
	for _, k := range slices.Sorted(maps.Keys(files)) {
		src := sources[k]
		if src == "" {
			src = "input"
		}
		out = append(out, InputFileView{Path: k, Source: src})
	}
	return out
}

func (a *app) handleState(w http.ResponseWriter, r *http.Request) error {
	s, err := a.collectState()
	if err != nil {
		return err
	}
	return sendJSON(w, s)
}

func (a *app) collectState() (*State, error) {
	p, err := engine.Open(a.configPath, a.store)
	if err != nil {
		return nil, err
	}
	rawBytes, _ := os.ReadFile(a.configPath)
	st := &State{
		GeneratedAt:    time.Now().UTC(),
		Project:        p.Config.Name,
		ConfigPath:     a.configPath,
		ConfigFile:     a.configFile,
		ConfigDir:      a.configDir,
		ConfigRevision: contentRevision(rawBytes),
		Store:          a.store,
		Config:         p.Config,
		RawConfig:      string(rawBytes),
		Snapshots:      []engine.SnapshotMeta{},
		Forks:          []ForkView{},
		Runs:           []RunSummary{},
		Comparisons:    []ComparisonSummary{},
		Jobs:           a.jobs.list(),
		ProjectFiles:   listProjectFiles(a.configDir, a.store),
		ExpectFiles:    []string{},
		InputFiles:     []InputFileView{},
		Warnings:       []string{},
	}
	for _, f := range st.ProjectFiles {
		low := strings.ToLower(filepath.Base(f))
		if strings.HasSuffix(low, ".json") && (strings.Contains(low, "expect") || strings.Contains(low, "approve")) {
			st.ExpectFiles = append(st.ExpectFiles, f)
		}
	}
	if fp, warn, err := inputs.Compute(p.Config, a.store); err == nil && fp != nil {
		st.InputFiles = classifyInputFiles(p.Config, fp.Files)
		st.Warnings = append(st.Warnings, warn...)
	}
	var forks []engine.ForkMeta
	if listing, err := p.List(); err != nil {
		st.Warnings = append(st.Warnings, "list store: "+err.Error())
	} else {
		st.Snapshots, forks = listing.Snapshots, listing.Forks
	}
	root, err := os.OpenRoot(a.store)
	if err != nil {
		for _, f := range forks {
			st.Forks = append(st.Forks, ForkView{ForkMeta: f, Status: "idle"})
		}
		return st, nil
	}
	defer root.Close()
	runs := map[string]RunSummary{}
	for _, e := range readHistory[engine.RunHistory](root, "runs") {
		if h := e.value; h.Fork != "" && h.Run >= 1 {
			rs := newRunSummary(h.RunResult, storeview.RunStatus(h.Error, h.OK), false, false)
			runs[rs.ID] = rs
		}
	}
	for _, f := range forks {
		st.Forks = append(st.Forks, a.scanFork(root, f, runs))
	}
	st.Runs = append(st.Runs, slices.Collect(maps.Values(runs))...)
	slices.SortFunc(st.Runs, func(x, y RunSummary) int { return y.StartedAt.Compare(x.StartedAt) })
	st.Runs = st.Runs[:min(len(st.Runs), 200)]
	for _, e := range readHistory[engine.ComparisonHistory](root, "comparisons") {
		if h := e.value; !h.CreatedAt.IsZero() {
			h.Report = nil
			st.Comparisons = append(st.Comparisons, ComparisonSummary{ID: e.name, ComparisonHistory: h})
		}
	}
	slices.SortFunc(st.Comparisons, func(x, y ComparisonSummary) int { return y.CreatedAt.Compare(x.CreatedAt) })
	st.Comparisons = st.Comparisons[:min(len(st.Comparisons), 100)]
	return st, nil
}

func readJSON(root *os.Root, rel string, v any) bool {
	f, err := storeview.SafeOpen(root, rel)
	if err != nil {
		return false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, engine.HistoryLimit+1))
	return err == nil && len(b) <= engine.HistoryLimit && decodeJSONBytes(b, v) == nil
}

type historyEntry[T any] struct {
	name  string
	value T
}

func listDir(root *os.Root, rel string, n int) []os.DirEntry {
	d, err := storeview.SafeOpen(root, rel)
	if err != nil {
		return nil
	}
	defer d.Close()
	entries, _ := d.ReadDir(n)
	return entries
}

func readHistory[T any](root *os.Root, kind string) []historyEntry[T] {
	var out []historyEntry[T]
	for _, e := range listDir(root, filepath.Join("history", kind), scanLimit) {
		var h T
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") && readJSON(root, filepath.Join("history", kind, e.Name()), &h) {
			out = append(out, historyEntry[T]{e.Name(), h})
		}
	}
	return out
}

func (a *app) scanFork(root *os.Root, meta engine.ForkMeta, runs map[string]RunSummary) ForkView {
	fv := ForkView{ForkMeta: meta, Status: "idle"}
	writer := false
	if f, err := storeview.SafeOpen(root, engine.ForkLockRelPath(meta.Name)); err == nil {
		writer, _ = lock.ProbeFile(f, false)
		if held, _ := lock.ProbeFile(f, true); held {
			fv.Status = "busy"
		}
		_ = f.Close()
	}
	runsRel := filepath.Join("forks", meta.Name, "runs")
	for _, e := range listDir(root, runsRel, scanLimit) {
		if !e.IsDir() {
			continue
		}
		rd := filepath.Join(runsRel, e.Name())
		hasCalls := false
		if cf, err := storeview.SafeOpen(root, filepath.Join(rd, "calls.jsonl")); err == nil {
			hasCalls = true
			_ = cf.Close()
		}
		var res engine.RunResult
		if readJSON(root, filepath.Join(rd, "run.json"), &res) && res.Fork != "" && res.Run >= 1 {
			res.Output = ""
			rs := newRunSummary(res, storeview.RunStatus(res.Error, res.OK), true, hasCalls)
			runs[rs.ID] = rs
			continue
		}
		var active engine.ActiveRun
		if !readJSON(root, filepath.Join(rd, "active.json"), &active) || active.Fork == "" || active.Run < 1 {
			continue
		}
		status := "interrupted"
		if owner, alive := storeview.ActiveOwnerPID(active); writer && alive {
			status = "running"
			if fv.Status != "running" {
				fv.Status, fv.PID = "running", owner
			}
		}
		rs := newRunSummary(active.RunResult, status, true, hasCalls)
		runs[rs.ID] = rs
	}
	return fv
}

func (a *app) runArtifacts(relDir string, setupLogs bool) ([]record.Call, map[string]string, bool) {
	calls, logs := []record.Call{}, map[string]string{}
	root, err := os.OpenRoot(a.store)
	if err != nil {
		return calls, logs, false
	}
	defer root.Close()
	names := slices.Clone(logNames)
	for _, e := range listDir(root, relDir, 200) {
		if key, ok := strings.CutSuffix(e.Name(), ".log"); ok && setupLogs && strings.HasPrefix(key, "setup-") {
			names = append(names, key)
		}
	}
	for _, name := range names {
		logs[name] = storeview.LogTail(root, filepath.Join(relDir, name+".log"), logUnavailable, logUnavailable)
	}
	cf, err := storeview.SafeOpen(root, filepath.Join(relDir, "calls.jsonl"))
	if err != nil {
		return calls, logs, false
	}
	defer cf.Close()
	loaded, err := record.Read(io.LimitReader(cf, callsLimit))
	if err == nil && loaded != nil {
		calls = loaded
	}
	return calls, logs, err == nil
}

func (a *app) handleRunDetail(w http.ResponseWriter, r *http.Request) error {
	fork := r.URL.Query().Get("fork")
	n, err := strconv.Atoi(r.URL.Query().Get("run"))
	switch {
	case !isValidEntityName(fork):
		return httpErr(http.StatusBadRequest, "invalid fork name")
	case err != nil || n < 1:
		return httpErr(http.StatusBadRequest, "invalid run number")
	}
	root, err := os.OpenRoot(a.store)
	if err != nil {
		return httpErr(http.StatusNotFound, "store unavailable")
	}
	defer root.Close()
	relDir := runRelDir(fork, n)
	var res engine.RunResult
	if !readJSON(root, filepath.Join(relDir, "run.json"), &res) {
		return httpErr(http.StatusNotFound, "run not retained on disk")
	}
	detail := RunDetail{RunSummary: newRunSummary(res, storeview.RunStatus(res.Error, res.OK), true, false)}
	detail.Calls, detail.Logs, detail.HasCalls = a.runArtifacts(relDir, true)
	return sendJSON(w, detail)
}

func (a *app) handleComparisonDetail(w http.ResponseWriter, r *http.Request) error {
	id := r.URL.Query().Get("id")
	if !isValidComparisonID(id) {
		return httpErr(http.StatusBadRequest, "invalid comparison id")
	}
	root, err := os.OpenRoot(a.store)
	if err != nil {
		return httpErr(http.StatusNotFound, "store unavailable")
	}
	defer root.Close()
	f, err := storeview.SafeOpen(root, filepath.Join("history", "comparisons", id))
	if errors.Is(err, os.ErrNotExist) {
		return httpErr(http.StatusNotFound, "comparison not found")
	} else if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, engine.HistoryLimit+1))
	if err != nil || len(b) > engine.HistoryLimit {
		return httpErr(http.StatusRequestEntityTooLarge, "comparison exceeds 4 MiB")
	}
	var h engine.ComparisonHistory
	if err := decodeJSONBytes(b, &h); err != nil {
		return err
	}
	return sendJSON(w, ComparisonSummary{ID: id, ComparisonHistory: h})
}

func listProjectFiles(dir, store string) []string {
	out := []string{}
	absStore, _ := filepath.Abs(store)
	var walk func(string, int)
	walk = func(cur string, depth int) {
		if depth > 4 {
			return
		}
		entries, _ := os.ReadDir(cur)
		for _, e := range entries {
			if len(out) >= 300 {
				return
			}
			full := filepath.Join(cur, e.Name())
			switch {
			case full == absStore:
			case !e.IsDir():
				if rel, err := filepath.Rel(dir, full); err == nil {
					out = append(out, filepath.ToSlash(rel))
				}
			case !skipDirs[e.Name()] && !strings.HasPrefix(e.Name(), "."):
				walk(full, depth+1)
			}
		}
	}
	walk(dir, 0)
	slices.Sort(out)
	return out
}
