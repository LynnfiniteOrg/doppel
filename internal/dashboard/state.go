package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
	"github.com/LynnfiniteOrg/doppel/internal/lock"
	"github.com/LynnfiniteOrg/doppel/internal/storeview"
)

const (
	maxEntries      = 20000
	maxRecords      = 2000
	scanMaxBytes    = int64(32 << 20)
	maxCachedFPs    = 256
	racyCleanWindow = time.Second
	errCacheTTL     = 30 * time.Second
	logPruned       = "Log unavailable (pruned or not retained)."
	logInvalid      = "Log unavailable."
)

var scanMaxEntries = maxEntries

var (
	logNames    = []string{"app", "scenario", "state"}
	historyKeys = []string{"database", "calls", "emails", "responses", "blocked", "setup"}
	skipped     = map[string]bool{".git": true, "node_modules": true, "venv": true, ".venv": true, "vendor": true, "__pycache__": true, ".cache": true, ".Trash": true}
)

type Store struct {
	ID        string `json:"id"`
	Path      string `json:"path"`
	Name      string `json:"name"`
	Snapshots int    `json:"snapshots"`
	Forks     int    `json:"forks"`
	Running   int    `json:"running"`
	PoolReady int    `json:"pool_ready"`
	DiskBytes int64  `json:"disk_bytes"`
}

type Fork struct {
	ID      string `json:"id"`
	StoreID string `json:"store_id"`
	Store   string `json:"store"`
	engine.ForkMeta
	Status string `json:"status"`
	PID    int    `json:"pid"`
}

type Run struct {
	ID      string `json:"id"`
	StoreID string `json:"store_id"`
	Store   string `json:"store"`
	engine.RunResult
	Status string `json:"status"`
}

type Comparison struct {
	ID      string `json:"id"`
	StoreID string `json:"store_id"`
	Store   string `json:"store"`
	engine.ComparisonHistory
}

type State struct {
	GeneratedAt time.Time    `json:"generated_at"`
	Stores      []Store      `json:"stores"`
	Forks       []Fork       `json:"forks"`
	Runs        []Run        `json:"runs"`
	Comparisons []Comparison `json:"comparisons"`
	Warnings    []string     `json:"warnings"`
}

type runDetail struct {
	Run
	Logs map[string]string `json:"logs"`
}

type detailQuery struct {
	run, comparison string
}

type scan struct {
	State
	runs         map[string]runDetail
	comparisons  map[string]Comparison
	seen         map[string]bool
	budget       int
	bytes        int64
	detail       detailQuery
	found        bool
	pendingPools []pendingPoolCheck
	legacyDisks  []legacyDiskWalk
}

type snapRecord struct {
	meta engine.SnapshotMeta
	tag  string
	stat os.FileInfo
}

type pendingPoolCheck struct {
	storeIdx   int
	storeAbs   string
	cfgPath    string
	snapInputs *inputs.Fingerprint
}

type legacyDiskWalk struct {
	rootPath string
	dir      string
	storeIdx int
	forkIdx  int
}

type pathStat struct {
	path    string
	exists  bool
	mode    fs.FileMode
	size    int64
	modTime time.Time
}

type cachedFingerprint struct {
	cfg           pathStat
	dirs          []pathStat
	files         []pathStat
	probes        []pathStat
	fp            *inputs.Fingerprint
	err           error
	failedEntries int
	failedBytes   int64
	checkedAt     time.Time
}

type fingerprintCache struct {
	mu      sync.Mutex
	entries map[string]cachedFingerprint
	hits    int
	misses  int
}

func newFingerprintCache() *fingerprintCache {
	return &fingerprintCache{entries: map[string]cachedFingerprint{}}
}

func statPath(p string) (pathStat, error) {
	info, err := os.Stat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return pathStat{path: p, exists: false}, nil
		}
		return pathStat{}, err
	}
	return pathStat{
		path:    p,
		exists:  true,
		mode:    info.Mode(),
		size:    info.Size(),
		modTime: info.ModTime(),
	}, nil
}

func statPaths(paths []string) []pathStat {
	out := make([]pathStat, 0, len(paths))
	for _, p := range paths {
		ps, err := statPath(p)
		if err != nil {
			out = append(out, pathStat{path: p})
			continue
		}
		out = append(out, ps)
	}
	return out
}

func samePathStat(ps pathStat, checkedAt time.Time, budget *int) (bool, error) {
	if budget != nil {
		if *budget <= 0 {
			return false, inputs.ErrBudgetExceeded
		}
		*budget--
	}
	if ps.exists && checkedAt.Sub(ps.modTime) < racyCleanWindow {
		return false, nil
	}
	cur, err := statPath(ps.path)
	if err != nil || cur.exists != ps.exists {
		return false, nil
	}
	if !ps.exists {
		return true, nil
	}
	return cur.mode == ps.mode && cur.size == ps.size && cur.modTime.Equal(ps.modTime), nil
}

func (e cachedFingerprint) valid(budget *int, availEntries int, availBytes int64) (bool, error) {
	if e.err != nil {
		if time.Since(e.checkedAt) >= errCacheTTL {
			return false, nil
		}
		if errors.Is(e.err, inputs.ErrBudgetExceeded) && (availEntries > e.failedEntries || availBytes > e.failedBytes) {
			return false, nil
		}
		if budget != nil {
			if *budget <= 0 {
				return false, inputs.ErrBudgetExceeded
			}
			*budget--
		}
		cur, err := statPath(e.cfg.path)
		return err == nil && cur.exists == e.cfg.exists && cur.mode == e.cfg.mode && cur.size == e.cfg.size && cur.modTime.Equal(e.cfg.modTime), nil
	}
	for _, list := range [][]pathStat{{e.cfg}, e.dirs, e.files, e.probes} {
		for _, ps := range list {
			ok, err := samePathStat(ps, e.checkedAt, budget)
			if err != nil || !ok {
				return false, err
			}
		}
	}
	return true, nil
}

func loadBoundedFingerprint(cfgPath, storeAbs string, budget *int, bytes *int64) (*inputs.Fingerprint, []string, []string, []string, error) {
	info, err := os.Stat(cfgPath)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, nil, nil, fmt.Errorf("config is not a regular file")
	}
	if *bytes <= 0 || info.Size() > int64(engine.HistoryLimit) || info.Size() > *bytes {
		return nil, nil, nil, nil, inputs.ErrBudgetExceeded
	}
	*bytes -= info.Size()
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	b := &inputs.Budget{
		Entries:     *budget,
		PerDir:      maxRecords,
		TotalBytes:  *bytes,
		MaxFileSize: int64(engine.HistoryLimit),
	}
	fp, _, err := inputs.ComputeBounded(cfg, b, storeAbs)
	*budget = max(0, b.Entries)
	*bytes = max(0, b.TotalBytes)
	return fp, b.Dirs, b.Files, b.Probes, err
}

func (c *fingerprintCache) get(cfgPath, storeAbs string, budget *int, bytes *int64) (*inputs.Fingerprint, error) {
	key := cfgPath + "\x00" + storeAbs
	c.mu.Lock()
	entry, ok := c.entries[key]
	c.mu.Unlock()
	if ok {
		availEntries, availBytes := *budget, *bytes
		valid, verr := entry.valid(budget, availEntries, availBytes)
		if verr != nil {
			return nil, verr
		}
		if valid {
			c.mu.Lock()
			c.hits++
			c.mu.Unlock()
			return entry.fp, entry.err
		}
	}
	checkedAt := time.Now()
	startEntries, startBytes := *budget, *bytes
	cfgStat, _ := statPath(cfgPath)
	fp, dirs, files, probes, err := loadBoundedFingerprint(cfgPath, storeAbs, budget, bytes)
	cached := cachedFingerprint{
		cfg:           cfgStat,
		fp:            fp,
		err:           err,
		failedEntries: startEntries,
		failedBytes:   startBytes,
		checkedAt:     checkedAt,
	}
	if err == nil {
		cached.dirs = statPaths(dirs)
		cached.files = statPaths(files)
		cached.probes = statPaths(probes)
	}
	c.mu.Lock()
	c.misses++
	if len(c.entries) >= maxCachedFPs {
		clear(c.entries)
	}
	c.entries[key] = cached
	c.mu.Unlock()
	return fp, err
}

func unavailableLogs(msg string) map[string]string {
	logs := map[string]string{}
	for _, name := range logNames {
		logs[name] = msg
	}
	return logs
}

func (s *scan) warn(path string, err error) {
	if len(s.Warnings) < 200 {
		s.Warnings = append(s.Warnings, fmt.Sprintf("%s: %v", path, err))
	}
}

func (s *scan) open(root *os.Root, path string) *os.File {
	f, err := storeview.SafeOpen(root, path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.warn(path, err)
		}
		return nil
	}
	return f
}

func (s *scan) entries(root *os.Root, path string) []os.DirEntry {
	if s.budget <= 0 {
		return nil
	}
	f := s.open(root, path)
	if f == nil {
		return nil
	}
	defer f.Close()
	limit := min(s.budget, maxRecords)
	entries, err := f.ReadDir(limit + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		s.warn(path, err)
	}
	n := min(len(entries), limit)
	s.budget -= n
	if len(entries) > n {
		s.warn(path, fmt.Errorf("entry limit reached"))
	}
	return entries[:n]
}

func (s *scan) dirBytes(root *os.Root, dir string) int64 {
	var total int64
	queue := []string{dir}
	for len(queue) > 0 {
		if s.budget <= 0 {
			s.warn(dir, fmt.Errorf("entry limit reached"))
			break
		}
		cur := queue[0]
		queue = queue[1:]
		for _, e := range s.entries(root, cur) {
			if e.Type()&os.ModeSymlink != 0 {
				continue
			}
			if e.IsDir() {
				queue = append(queue, filepath.Join(cur, e.Name()))
				continue
			}
			if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
				total += info.Size()
			}
		}
	}
	return total
}

func (s *scan) read(root *os.Root, path string, v any) bool {
	f := s.open(root, path)
	if f == nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		s.warn(path, fmt.Errorf("not a regular file"))
		return false
	}
	if s.bytes <= 0 {
		s.warn(path, fmt.Errorf("metadata read budget reached"))
		return false
	}
	b, err := io.ReadAll(io.LimitReader(f, min(int64(engine.HistoryLimit+1), s.bytes+1)))
	s.bytes -= int64(len(b))
	if err == nil && len(b) > engine.HistoryLimit {
		err = fmt.Errorf("metadata exceeds 4 MiB")
	}
	if err == nil {
		err = json.Unmarshal(b, v)
	}
	if err != nil {
		s.warn(path, err)
		return false
	}
	return true
}

func (s *scan) logs(root *os.Root, dir string) map[string]string {
	logs := map[string]string{}
	for _, name := range logNames {
		logs[name] = storeview.LogTail(root, filepath.Join(dir, name+".log"), logGone, logInvalid)
	}
	return logs
}

func (s *scan) probe(root *os.Root, path string, exclusive bool) bool {
	f, err := storeview.SafeOpen(root, path)
	if err != nil {
		return false
	}
	defer f.Close()
	held, err := lock.ProbeFile(f, exclusive)
	if err != nil {
		s.warn(path, err)
	}
	return held
}

func (s *scan) addRun(st Store, r engine.RunResult, status string, logs map[string]string) string {
	if r.Fork == "" || r.Run < 1 {
		s.warn(st.Path, fmt.Errorf("invalid run metadata"))
		return ""
	}
	id := storeview.OpaqueID(16, st.ID, r.Fork, strconv.Itoa(r.Run), r.StartedAt.UTC().Format(time.RFC3339Nano))
	if r.Calls == nil {
		r.Calls = map[string]int{}
	}
	s.runs[id] = runDetail{Run: Run{ID: id, StoreID: st.ID, Store: st.Path, RunResult: r, Status: status}, Logs: logs}
	return id
}

func (s *scan) addForkRun(root *os.Root, st Store, dir string, r engine.RunResult, status string) {
	if id := s.addRun(st, r, status, nil); id != "" && id == s.detail.run {
		detail := s.runs[id]
		detail.Logs = s.logs(root, dir)
		s.runs[id] = detail
	}
}

func eachHistory(entries []os.DirEntry, path, kind string, visit func(p, name string)) {
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			visit(filepath.Join(path, "history", kind, e.Name()), e.Name())
		}
	}
}

func withinHistoryBudget(remaining int64, batches ...[]os.DirEntry) bool {
	for _, entries := range batches {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			info, err := e.Info()
			if err != nil || info.Size() < 0 || info.Size() > remaining {
				return false
			}
			remaining -= info.Size()
		}
	}
	return true
}

func (s *scan) history(root *os.Root, st Store, path string) {
	runs := s.entries(root, filepath.Join(path, "history", "runs"))
	comparisons := s.entries(root, filepath.Join(path, "history", "comparisons"))
	if s.detail.comparison != "" {
		for i, e := range comparisons {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") && storeview.OpaqueID(16, st.ID, e.Name()) == s.detail.comparison {
				if withinHistoryBudget(s.bytes, runs, comparisons[:i+1]) {
					runs, comparisons = nil, comparisons[i:i+1]
					s.found = true
				}
				break
			}
		}
	}
	eachHistory(runs, path, "runs", func(p, _ string) {
		var record struct {
			engine.RunHistory
			Outcome *bool `json:"ok"`
		}
		switch {
		case !s.read(root, p, &record):
		case record.SchemaVersion != engine.HistoryVersion || record.Outcome == nil || !validRun(record.RunResult):
			s.warn(p, fmt.Errorf("incomplete or invalid run history"))
		default:
			record.OK = *record.Outcome
			s.addRun(st, record.RunResult, storeview.RunStatus(record.Error, record.OK), unavailableLogs(logPruned))
		}
	})
	eachHistory(comparisons, path, "comparisons", func(p, name string) {
		var record struct {
			engine.ComparisonHistory
			Verdict *bool `json:"equal"`
		}
		switch {
		case !s.read(root, p, &record):
		case record.Verdict == nil || !validComparison(record.ComparisonHistory):
			s.warn(p, fmt.Errorf("incomplete or invalid comparison history"))
		default:
			record.Equal = *record.Verdict
			v := Comparison{storeview.OpaqueID(16, st.ID, name), st.ID, st.Path, record.ComparisonHistory}
			s.comparisons[v.ID] = v
		}
	})
}

func (s *scan) fork(root *os.Root, st *Store, path, name string, storeIdx int) {
	dir := filepath.Join(path, "forks", name)
	var m engine.ForkMeta
	if !s.read(root, filepath.Join(dir, "fork.json"), &m) {
		return
	}
	m.Name, m.Path, m.Runs, m.FailedRuns = name, filepath.Join(root.Name(), dir), 0, 0
	fork := Fork{ID: storeview.OpaqueID(16, st.ID, name, m.CreatedAt.String()), StoreID: st.ID, Store: st.Path, ForkMeta: m, Status: "idle"}
	lockPath := filepath.Join(path, engine.ForkLockRelPath(name))
	writer := s.probe(root, lockPath, false)
	if s.probe(root, lockPath, true) {
		fork.Status = "busy"
	}
	for _, re := range s.entries(root, filepath.Join(dir, "runs")) {
		if !re.IsDir() {
			continue
		}
		rd := filepath.Join(dir, "runs", re.Name())
		var record struct {
			engine.RunResult
			Outcome *bool `json:"ok"`
		}
		if s.read(root, filepath.Join(rd, "run.json"), &record) {
			r := record.RunResult
			if record.Outcome == nil || !validRun(r) {
				s.warn(rd, fmt.Errorf("incomplete or invalid completed run"))
				continue
			}
			r.OK = *record.Outcome
			if r.Error != "" {
				fork.FailedRuns++
			} else {
				fork.Runs++
			}
			s.addForkRun(root, *st, rd, r, storeview.RunStatus(r.Error, r.OK))
			continue
		}
		var active engine.ActiveRun
		if s.read(root, filepath.Join(rd, "active.json"), &active) {
			status := "interrupted"
			if owner, alive := storeview.ActiveOwnerPID(active); writer && alive {
				status, fork.Status, fork.PID = "running", "running", owner
			}
			s.addForkRun(root, *st, rd, active.RunResult, status)
		} else if n, err := strconv.Atoi(re.Name()); err == nil {
			s.addRun(*st, engine.RunResult{Fork: name, Run: n, Error: "Run has no completed metadata or active marker."}, "interrupted", nil)
		}
	}
	st.Forks++
	st.DiskBytes += m.DiskBytes
	if fork.Status == "running" {
		st.Running++
	}
	forkIdx := len(s.Forks)
	s.Forks = append(s.Forks, fork)
	if m.DiskBytes == 0 {
		s.legacyDisks = append(s.legacyDisks, legacyDiskWalk{rootPath: root.Name(), dir: dir, storeIdx: storeIdx, forkIdx: forkIdx})
	}
}

func (s *scan) store(root *os.Root, path string) {
	abs := filepath.Join(root.Name(), path)
	if s.seen[abs] {
		return
	}
	s.seen[abs] = true
	storeIdx := len(s.Stores)
	st := Store{ID: storeview.OpaqueID(16, abs), Path: abs, Name: filepath.Base(abs)}
	if st.Name == ".doppel" {
		st.Name = filepath.Base(filepath.Dir(abs))
	}
	var snaps []*snapRecord
	snapByName := map[string]*snapRecord{}
	for _, e := range s.entries(root, filepath.Join(path, "snapshots")) {
		var m engine.SnapshotMeta
		snapRel := filepath.Join(path, "snapshots", e.Name())
		if e.IsDir() && s.read(root, filepath.Join(snapRel, "snapshot.json"), &m) {
			if m.DiskBytes == 0 {
				s.legacyDisks = append(s.legacyDisks, legacyDiskWalk{rootPath: root.Name(), dir: snapRel, storeIdx: storeIdx, forkIdx: -1})
			}
			st.Snapshots++
			st.DiskBytes += m.DiskBytes
			tag := ""
			if !m.CreatedAt.IsZero() {
				tag = m.CreatedAt.UTC().Format("20060102T150405.000000000Z")
			}
			stat, _ := root.Lstat(snapRel)
			rec := &snapRecord{meta: m, tag: tag, stat: stat}
			snaps = append(snaps, rec)
			snapByName[e.Name()] = rec
		}
	}
	s.history(root, st, path)
	if s.found {
		return
	}
	for _, e := range s.entries(root, filepath.Join(path, "forks")) {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			s.fork(root, &st, path, e.Name(), storeIdx)
		}
	}
	poolSnaps := s.entries(root, filepath.Join(path, "forks", ".pool"))
	fallbackCfg := ""
	if len(poolSnaps) > 0 && filepath.Base(abs) == ".doppel" {
		fallbackCfg = filepath.Join(filepath.Dir(abs), config.DefaultFile)
	}
	for _, snapDir := range poolSnaps {
		if !snapDir.IsDir() || strings.HasPrefix(snapDir.Name(), ".") {
			continue
		}
		rec := snapByName[snapDir.Name()]
		if rec == nil {
			if info, err := root.Lstat(filepath.Join(path, "snapshots", snapDir.Name())); err == nil {
				for _, cand := range snaps {
					if cand.stat != nil && os.SameFile(info, cand.stat) {
						rec = cand
						break
					}
				}
			}
		}
		prefix := ""
		var snapInputs *inputs.Fingerprint
		if rec != nil {
			if rec.tag != "" {
				prefix = "ready-" + rec.tag + "-"
			}
			snapInputs = rec.meta.Inputs
		}
		for _, entry := range s.entries(root, filepath.Join(path, "forks", ".pool", snapDir.Name())) {
			if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "ready-") {
				continue
			}
			var pm struct {
				DiskBytes  int64  `json:"disk_bytes"`
				ConfigPath string `json:"config_path"`
			}
			if s.read(root, filepath.Join(path, "forks", ".pool", snapDir.Name(), entry.Name(), ".pool.json"), &pm) {
				st.DiskBytes += pm.DiskBytes
				if prefix != "" && strings.HasPrefix(entry.Name(), prefix) {
					cfgPath := pm.ConfigPath
					if cfgPath == "" {
						cfgPath = fallbackCfg
					}
					if snapInputs == nil || cfgPath == "" {
						st.PoolReady++
					} else {
						s.pendingPools = append(s.pendingPools, pendingPoolCheck{
							storeIdx:   storeIdx,
							storeAbs:   abs,
							cfgPath:    cfgPath,
							snapInputs: snapInputs,
						})
					}
				}
			}
		}
	}
	s.Stores = append(s.Stores, st)
}

func (s *scan) isStore(root *os.Root, path string, containers map[string]bool) bool {
	if containers["snapshots"] && containers["forks"] {
		return true
	}
	for _, kind := range []struct{ dir, marker string }{{"snapshots", "snapshot.json"}, {"forks", "fork.json"}} {
		if !containers[kind.dir] {
			continue
		}
		if filepath.Base(filepath.Join(root.Name(), path)) == ".doppel" {
			return true
		}
		for _, child := range s.entries(root, filepath.Join(path, kind.dir)) {
			if !child.IsDir() {
				continue
			}
			if f, err := storeview.SafeOpen(root, filepath.Join(path, kind.dir, child.Name(), kind.marker)); err == nil {
				f.Close()
				return true
			}
		}
	}
	if containers["history"] {
		for _, kind := range []string{"runs", "comparisons"} {
			for _, child := range s.entries(root, filepath.Join(path, "history", kind)) {
				if child.Type().IsRegular() && strings.HasSuffix(child.Name(), ".json") {
					return true
				}
			}
		}
	}
	return false
}

func (s *scan) discover(root *os.Root, path string, depth int) {
	if depth > 8 || s.budget <= 0 {
		s.warn(path, fmt.Errorf("discovery depth or entry limit reached"))
		return
	}
	entries := s.entries(root, path)
	containers := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() {
			containers[e.Name()] = true
		}
	}
	if s.isStore(root, path, containers) {
		s.store(root, path)
		return
	}
	for _, e := range entries {
		if s.found {
			return
		}
		if e.IsDir() && !skipped[e.Name()] {
			s.discover(root, filepath.Join(path, e.Name()), depth+1)
		}
	}
}

func collect(roots []string, direct string, detailID ...string) *scan {
	did := ""
	if len(detailID) > 0 {
		did = detailID[0]
	}
	return collectWith(roots, direct, detailQuery{run: did}, nil, false)
}

func collectWith(roots []string, direct string, detail detailQuery, fpCache *fingerprintCache, skipHeavy bool) *scan {
	s := &scan{
		State:       State{GeneratedAt: time.Now().UTC(), Stores: []Store{}, Forks: []Fork{}, Runs: []Run{}, Comparisons: []Comparison{}, Warnings: []string{}},
		runs:        map[string]runDetail{},
		comparisons: map[string]Comparison{},
		seen:        map[string]bool{},
		budget:      scanMaxEntries,
		bytes:       scanMaxBytes,
		detail:      detail,
	}
	paths := roots
	if direct != "" {
		paths = []string{direct}
	}
	for _, path := range paths {
		if s.found {
			break
		}
		r, err := os.OpenRoot(path)
		if err != nil {
			s.warn(path, err)
			continue
		}
		if direct != "" {
			s.store(r, ".")
		} else {
			s.discover(r, ".", 0)
		}
		r.Close()
	}
	if !skipHeavy {
		reqMemo := map[string]struct {
			fp  *inputs.Fingerprint
			err error
		}{}
		warnedFP := map[string]bool{}
		for _, pc := range s.pendingPools {
			key := pc.cfgPath + "\x00" + pc.storeAbs
			res, ok := reqMemo[key]
			if !ok {
				if fpCache != nil {
					res.fp, res.err = fpCache.get(pc.cfgPath, pc.storeAbs, &s.budget, &s.bytes)
				} else {
					res.fp, _, _, _, res.err = loadBoundedFingerprint(pc.cfgPath, pc.storeAbs, &s.budget, &s.bytes)
				}
				reqMemo[key] = res
			}
			if res.err != nil {
				if errors.Is(res.err, inputs.ErrBudgetExceeded) && !warnedFP[key] {
					warnedFP[key] = true
					s.warn(pc.cfgPath, res.err)
				}
			} else if res.fp != nil {
				if stKind, _ := inputs.Check(pc.snapInputs, res.fp); stKind == inputs.Stale {
					continue
				}
			}
			s.Stores[pc.storeIdx].PoolReady++
		}
		rootsByPath := map[string]*os.Root{}
		for _, lw := range s.legacyDisks {
			r, ok := rootsByPath[lw.rootPath]
			if !ok {
				opened, err := os.OpenRoot(lw.rootPath)
				if err != nil {
					s.warn(lw.dir, err)
					continue
				}
				r = opened
				rootsByPath[lw.rootPath] = r
			}
			b := s.dirBytes(r, lw.dir)
			s.Stores[lw.storeIdx].DiskBytes += b
			if lw.forkIdx >= 0 {
				s.Forks[lw.forkIdx].DiskBytes = b
			}
		}
		for _, r := range rootsByPath {
			r.Close()
		}
	}
	for _, r := range s.runs {
		summary := r.Run
		summary.Output = ""
		s.Runs = append(s.Runs, summary)
	}
	for _, c := range s.comparisons {
		summary := c
		summary.Report = nil
		s.Comparisons = append(s.Comparisons, summary)
	}
	return s
}

func validComparison(h engine.ComparisonHistory) bool {
	if h.SchemaVersion != engine.HistoryVersion || h.CreatedAt.IsZero() || strings.TrimSpace(h.A) == "" || strings.TrimSpace(h.B) == "" || h.DurationMS < 0 {
		return false
	}
	for _, key := range historyKeys {
		if count, ok := h.Changes[key]; !ok || count < 0 {
			return false
		}
	}
	return h.Changes["files"] >= 0 && h.Changes["sms"] >= 0
}

func validRun(r engine.RunResult) bool {
	return strings.TrimSpace(r.Fork) != "" && r.Run > 0 && !r.StartedAt.IsZero() && r.DurationMS >= 0
}
