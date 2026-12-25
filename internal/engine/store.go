package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
	"github.com/LynnfiniteOrg/doppel/internal/lock"
	"github.com/LynnfiniteOrg/doppel/internal/ownfile"
	"github.com/LynnfiniteOrg/doppel/internal/proc"
)

type Project struct {
	inputDigests *inputs.DigestCache
	history      *historyWrites
	ephemeral    *ephemeralForks
	Config       *config.Config
	ConfigFile   string
	Store        string
}

func Open(path, store string) (*Project, error) {
	c, err := config.Load(path)
	if err != nil {
		return nil, err
	}
	if store == "" {
		store = filepath.Join(c.Dir, ".doppel")
	}
	abs, err := filepath.Abs(store)
	if err != nil {
		return nil, err
	}
	return &Project{Config: c, ConfigFile: filepath.Base(path), Store: abs}, nil
}

var namePattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]{0,62}[A-Za-z0-9_-])?$`)

func isWindowsReservedName(name string) bool {
	stem, _, _ := strings.Cut(strings.ToLower(name), ".")
	switch stem {
	case "con", "prn", "aux", "nul",
		"com0", "com1", "com2", "com3", "com4", "com5", "com6", "com7", "com8", "com9",
		"lpt0", "lpt1", "lpt2", "lpt3", "lpt4", "lpt5", "lpt6", "lpt7", "lpt8", "lpt9":
		return true
	}
	return false
}

func checkName(kind, name string) error {
	if !namePattern.MatchString(name) {
		return errorf(ErrInvalidName, "%s name %q must be 1-64 letters, digits, dots, dashes or underscores, starting with a letter or digit and not ending with a dot", kind, name)
	}
	if isWindowsReservedName(name) {
		return errorf(ErrInvalidName, "%s name %q is the name of a device on Windows", kind, name)
	}
	return nil
}

func ForkLockRelPath(name string) string          { return filepath.Join("forks", ".locks", ForkLockName(name)) }
func (p *Project) snapshotDir(name string) string { return filepath.Join(p.Store, "snapshots", name) }
func (p *Project) forksRoot() string              { return filepath.Join(p.Store, "forks") }
func (p *Project) forkLocksDir() string           { return filepath.Join(p.Store, "forks", ".locks") }
func (p *Project) forkTrashDir() string           { return filepath.Join(p.Store, "forks", ".trash") }

func (p *Project) forkDir(name string) string {
	if dir, ok := p.ephemeral.path(name); ok {
		return dir
	}
	return filepath.Join(p.Store, "forks", name)
}

type SnapshotMeta struct {
	HTTPRecorded bool                `json:"http_recorded"`
	Name         string              `json:"name"`
	Project      string              `json:"project"`
	State        config.State        `json:"state"`
	Clock        string              `json:"clock"`
	Seed         string              `json:"seed"`
	CreatedAt    time.Time           `json:"created_at"`
	DurationMS   int64               `json:"duration_ms"`
	Rows         map[string]int      `json:"rows"`
	Files        int                 `json:"files"`
	DiskBytes    int64               `json:"disk_bytes,omitempty"`
	BlockedHosts []string            `json:"blocked_hosts,omitempty"`
	Path         string              `json:"path"`
	Warnings     []string            `json:"warnings,omitempty"`
	Inputs       *inputs.Fingerprint `json:"inputs,omitempty"`
	Stale        inputs.Staleness    `json:"stale,omitempty"`
	StaleInputs  []inputs.Change     `json:"stale_inputs,omitempty"`
	ClockEnd     string              `json:"clock_end,omitempty"`
}

type ForkMeta struct {
	Name              string           `json:"name"`
	Snapshot          string           `json:"snapshot"`
	SnapshotCreatedAt time.Time        `json:"snapshot_created_at"`
	Method            clone.Method     `json:"method"`
	Pooled            bool             `json:"pooled,omitempty"`
	CreatedAt         time.Time        `json:"created_at"`
	DurationMS        float64          `json:"duration_ms"`
	DiskBytes         int64            `json:"disk_bytes,omitempty"`
	InitialDiskBytes  int64            `json:"initial_disk_bytes,omitempty"`
	DeltaBytes        int64            `json:"delta_bytes,omitempty"`
	Path              string           `json:"path"`
	Runs              int              `json:"runs"`
	FailedRuns        int              `json:"failed_runs"`
	Stale             inputs.Staleness `json:"stale,omitempty"`
	StaleInputs       []inputs.Change  `json:"stale_inputs,omitempty"`
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return ownfile.Write(path, append(b, '\n'), 0o644)
}

func writeJSONAtomic(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return moveAway(tmpName, path)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

var errInvalidSnapshotMetadata = errors.New("invalid snapshot.json")

func (p *Project) LoadSnapshot(name string) (*SnapshotMeta, error) {
	if err := checkName("snapshot", name); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(p.snapshotDir(name), "snapshot.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errorf(ErrSnapshotNotFound, "no snapshot named %q", name)
		}
		return nil, err
	}
	var m SnapshotMeta
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%w: %w", errInvalidSnapshotMetadata, err)
	}
	m.Path = p.snapshotDir(name)
	return &m, nil
}

func (p *Project) canonicalForkName(name string) string {
	entries, err := os.ReadDir(filepath.Join(p.Store, "forks"))
	if err != nil {
		return name
	}
	fallback := ""
	key := forkKey(name)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if e.Name() == name {
			return e.Name()
		}
		if fallback == "" && forkKey(e.Name()) == key {
			fallback = e.Name()
		}
	}
	if fallback != "" {
		return fallback
	}
	return name
}

func (p *Project) LoadFork(name string) (*ForkMeta, error) {
	return p.loadFork(name, p.canonicalForkName(name))
}

func (p *Project) loadFork(name, canon string) (*ForkMeta, error) {
	m, err := p.readForkMeta(name, canon)
	if err != nil {
		return nil, err
	}
	runs, _ := p.savedRuns(canon)
	m.Runs, m.FailedRuns = len(runs.done), runs.failed
	return m, nil
}

func (p *Project) readForkMeta(name, canon string) (*ForkMeta, error) {
	if err := p.forkExists(name); err != nil {
		return nil, err
	}
	var m ForkMeta
	if err := readJSON(filepath.Join(p.forkDir(canon), "fork.json"), &m); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errorf(ErrForkNotFound, "no fork named %q", name)
		}
		return nil, err
	}
	m.Name = canon
	m.Path = p.forkDir(canon)
	return &m, nil
}

func (p *Project) runDirs(fork string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(p.forkDir(fork), "runs"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var dirs []string
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); e.IsDir() && err == nil {
			dirs = append(dirs, filepath.Join(p.forkDir(fork), "runs", e.Name()))
		}
	}
	sort.Strings(dirs)
	return dirs, nil
}

type savedRun struct {
	dir   string
	calls map[string]int
}

type savedRuns struct {
	done       []savedRun
	failed     int
	died       int
	unreadable error
}

func (p *Project) savedRuns(fork string) (runs savedRuns, err error) {
	dirs, err := p.runDirs(fork)
	if err != nil {
		return runs, err
	}
	for _, dir := range dirs {
		r, err := readRun(dir)
		if err != nil && runs.unreadable == nil {
			runs.unreadable = unreadableRun(fork, dir, err)
		}
		if err != nil || r.Error != "" {
			runs.failed++
			continue
		}
		runs.done = append(runs.done, savedRun{dir, r.Calls})
		if r.AppExited {
			runs.died++
		}
	}
	return runs, nil
}

func readRun(dir string) (*RunResult, error) {
	report, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("run.json is missing")
	}
	if err != nil {
		return nil, err
	}
	var saved struct {
		RunResult
		OK    *bool           `json:"ok"`
		Calls map[string]*int `json:"calls"`
	}
	damaged := errors.New("run.json is damaged")
	if json.Unmarshal(report, &saved) != nil || saved.OK == nil || saved.StartedAt.IsZero() || saved.Calls == nil {
		return nil, damaged
	}
	number, err := strconv.Atoi(filepath.Base(dir))
	if fork := filepath.Base(filepath.Dir(filepath.Dir(dir))); err != nil || saved.Run != number || forkKey(saved.Fork) != forkKey(fork) {
		return nil, errors.New("run.json belongs to another run")
	}
	saved.RunResult.OK, saved.RunResult.Calls = *saved.OK, make(map[string]int, len(saved.Calls))
	for service, made := range saved.Calls {
		if made == nil || *made < 0 {
			return nil, damaged
		}
		saved.RunResult.Calls[service] = *made
	}
	return &saved.RunResult, nil
}

func unreadableRun(fork, dir string, why error) error {
	return errorf(ErrRunUnreadable, "fork %s can't be compared, because its run %s can't be read: %v. Make a new fork, repeat the runs there and compare that one. If check made this fork, run check again.", fork, filepath.Base(dir), why)
}

func (p *Project) runsToCompare(f *ForkMeta, name string) (done []savedRun, warnings []string, err error) {
	runs, err := p.savedRuns(f.Name)
	if err != nil {
		return nil, nil, err
	}
	f.Runs, f.FailedRuns = len(runs.done), runs.failed
	if runs.unreadable != nil {
		return nil, nil, runs.unreadable
	}
	if f.Runs == 0 {
		return nil, nil, errorf(ErrForkNotRun, "fork %s has no completed run; run it first", name)
	}
	if runs.failed > 0 {
		warnings = append(warnings, fmt.Sprintf("fork %s has %d failed runs: their calls are left out, but any database and file changes they made are included", name, runs.failed))
	}
	if runs.died > 0 {
		warnings = append(warnings, fmt.Sprintf("fork %s: the app died during %d of its runs, so they may be incomplete", name, runs.died))
	}
	return runs.done, warnings, nil
}

type Listing struct {
	Snapshots []SnapshotMeta `json:"snapshots"`
	Forks     []ForkMeta     `json:"forks"`
	Pool      []PoolStatus   `json:"pool,omitempty"`
}

func (p *Project) List() (*Listing, error) {
	if err := p.recoverPublications(context.Background()); err != nil {
		return nil, err
	}
	l := &Listing{Snapshots: []SnapshotMeta{}, Forks: []ForkMeta{}}
	project, _, perr := p.fingerprint()
	if perr != nil {
		project = nil
	}
	for _, kind := range []string{"snapshots", "forks"} {
		entries, err := os.ReadDir(filepath.Join(p.Store, kind))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			if kind == "snapshots" {
				if m, err := p.LoadSnapshot(e.Name()); err == nil {
					if m.DiskBytes == 0 {
						m.DiskBytes = dirBytes(m.Path)
					}
					m.Stale, m.StaleInputs = inputs.Check(m.Inputs, project)
					l.Snapshots = append(l.Snapshots, *m)
				}
			} else if m, err := p.loadFork(e.Name(), e.Name()); err == nil {
				if m.DiskBytes == 0 {
					m.DiskBytes = dirBytes(m.Path)
				}
				var made SnapshotMeta
				if readJSON(filepath.Join(m.Path, "snapshot.json"), &made) == nil {
					m.Stale, m.StaleInputs = inputs.Check(made.Inputs, project)
				} else {
					m.Stale = inputs.Unknown
				}
				l.Forks = append(l.Forks, *m)
			}
		}
	}
	l.Pool = p.listingPools()
	return l, nil
}

func (p *Project) RemoveFork(name string) error {
	_, err := p.RemoveForks(name)
	return err
}

func (p *Project) RemoveForks(names ...string) (removed []string, err error) {
	removed = []string{}
	var left []*leftFiles
	for _, name := range names {
		ok, l, rerr := p.removeForkIf(name, nil)
		if ok {
			removed = append(removed, name)
		}
		if l != nil {
			left = append(left, l)
		}
		if rerr != nil {
			err = rerr
			break
		}
	}
	if len(removed) > 0 {
		p.collectRetired()
		p.tidyForks()
	}
	return removed, withFilesLeft(err, left)
}

func withFilesLeft(err error, left []*leftFiles) error {
	var still []string
	for _, l := range left {
		if lerr := l.err(); lerr != nil {
			still = append(still, lerr.Error())
		}
	}
	if len(still) == 0 {
		return err
	}
	all := strings.Join(still, "; ")
	if err == nil {
		return errorf(ErrForkFilesLeft, "%s", all)
	}
	var coded *Error
	if errors.As(err, &coded) {
		return &Error{Code: coded.Code, Message: coded.Message + "; also: " + all}
	}
	return fmt.Errorf("%w; also: %s", err, all)
}

func FilesLeft(err error) bool { return hasCode(err, ErrForkFilesLeft) }

type leftFiles struct {
	name, path string
	cause      error
}

func (l *leftFiles) err() error {
	if l == nil {
		return nil
	}
	if _, err := os.Lstat(l.path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return errorf(ErrForkFilesLeft, "fork %q is removed, but not all of its files could be deleted from %s: %v (the next rm or prune tries again)", l.name, l.path, l.cause)
}

func moveFailed(name string, err error) error {
	if heldOpen(err) {
		return errorf(ErrForkBusy, "fork %q is in use: another program has one of its files open (%v)", name, err)
	}
	return fmt.Errorf("move fork %q away: %w", name, err)
}

func (p *Project) removeForkIf(name string, keep func(ForkMeta) (bool, error)) (removed bool, left *leftFiles, err error) {
	l, err := p.lockFork(name, true)
	if err != nil {
		return false, nil, err
	}
	if keep != nil {
		m, err := p.readForkMeta(name, p.canonicalForkName(name))
		if err == nil {
			var k bool
			if k, err = keep(*m); err == nil && k {
				l.unlock()
				return false, nil, nil
			}
		}
		if err != nil {
			l.unlock()
			return false, nil, err
		}
	}
	trash, err := p.moveToTrash(name)
	if err != nil {
		l.unlock()
		return false, nil, err
	}
	p.letGo(l, name)
	removeDatabaseDirs(trash)
	if err := removeAll(trash); err != nil {
		return true, &leftFiles{name: name, path: trash, cause: err}, nil
	}
	return true, nil, nil
}

func removeDatabaseDirs(trash string) {
	info, err := os.Lstat(trash)
	if err != nil || info.Mode().Type() != fs.ModeDir {
		return
	}
	root, err := os.OpenRoot(trash)
	if err != nil {
		return
	}
	defer root.Close()
	if here, err := root.Stat("."); err != nil || !os.SameFile(info, here) {
		return
	}
	base, err := root.OpenRoot(filepath.Join("state", "base"))
	if err != nil {
		return
	}
	defer base.Close()
	entries, err := fs.ReadDir(base.FS(), ".")
	if err != nil || len(entries) < 2 {
		return
	}
	workers := min(4, len(entries))
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			for j := i; j < len(entries); j += workers {
				if entry := entries[j]; entry.IsDir() {
					_ = base.RemoveAll(entry.Name())
				}
			}
		})
	}
	wg.Wait()
}

func (p *Project) moveToTrash(name string) (trash string, err error) {
	if trash, ok, err := p.ephemeral.discard(name); ok {
		return trash, err
	}
	trashes, err := p.ownDir(".trash", true)
	if err != nil {
		return "", fmt.Errorf("remove fork %q: %w", name, err)
	}
	token := make([]byte, 8)
	rand.Read(token)
	trash = filepath.Join(trashes, hex.EncodeToString(token))
	if err := moveAway(p.forkDir(name), trash); err != nil {
		return "", moveFailed(name, err)
	}
	return trash, nil
}

func (p *Project) ownDir(name string, create bool) (string, error) {
	forks := filepath.Join(p.Store, "forks")
	dir := filepath.Join(forks, name)
	for _, d := range []string{forks, dir} {
		if create {
			if err := os.MkdirAll(d, 0o755); err != nil {
				return "", err
			}
		}
		info, err := os.Lstat(d)
		if err != nil {
			return "", err
		}
		if !ownDirectory(info) {
			return "", fmt.Errorf("%s is not a directory of its own (a link?), so doppel won't lock or delete through it", d)
		}
	}
	return dir, nil
}

func ownDirectory(info os.FileInfo) bool { return info.IsDir() }

func (p *Project) tidyForks() {
	p.emptyForkTrash()
	p.reclaimForkLocks()
}

func (p *Project) emptyForkTrash() {
	dir, err := p.ownDir(".trash", false)
	if err != nil {
		return
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		os.RemoveAll(filepath.Join(dir, e.Name()))
	}
}

const reclaimAfter = time.Minute

func (p *Project) reclaimForkLocks() {
	dir, err := p.ownDir(".locks", false)
	if err != nil {
		return
	}
	files, _ := os.ReadDir(dir)
	if len(files) == 0 {
		return
	}
	forks, err := os.ReadDir(filepath.Join(p.Store, "forks"))
	if err != nil {
		return
	}
	live := map[string]bool{}
	for _, f := range forks {
		if f.IsDir() {
			live[forkKey(f.Name())] = true
		}
	}
	newest := map[string]time.Time{}
	for _, f := range files {
		key, ok := strings.CutSuffix(f.Name(), ".lock")
		if !ok {
			if key, ok = strings.CutSuffix(f.Name(), ".pid"); !ok {
				continue
			}
		}
		if live[key] || checkName("fork", key) != nil || forkKey(key) != key {
			continue
		}
		at := time.Now()
		if info, err := f.Info(); err == nil {
			at = info.ModTime()
		}
		if at.After(newest[key]) {
			newest[key] = at
		}
	}
	for _, key := range slices.Sorted(maps.Keys(newest)) {
		if time.Since(newest[key]) < reclaimAfter {
			continue
		}
		l, err := lockLeftName(dir, key)
		if errors.Is(err, os.ErrNotExist) {
			pidFile := filepath.Join(dir, key+".pid")
			if info, err := os.Lstat(pidFile); err == nil && time.Since(info.ModTime()) >= reclaimAfter {
				os.Remove(pidFile)
			}
			continue
		}
		if err != nil {
			continue
		}
		p.letGo(l, key)
	}
}

func lockLeftName(locks, key string) (*forkLock, error) {
	l, err := lock.TryExisting(filepath.Join(locks, key+".lock"))
	if err != nil {
		return nil, err
	}
	held := &forkLock{l: l, pidFile: filepath.Join(locks, key+".pid")}
	writePid(held.pidFile)
	return held, nil
}

func (p *Project) letGo(l *forkLock, name string) {
	if p.keyHasDirectory(forkKey(name)) {
		l.unlock()
	} else {
		l.forget()
	}
}

func (p *Project) keyHasDirectory(key string) bool {
	forks, err := os.ReadDir(filepath.Join(p.Store, "forks"))
	if err != nil {
		return true
	}
	for _, f := range forks {
		if f.IsDir() && forkKey(f.Name()) == key {
			return true
		}
	}
	return false
}

func (p *Project) RemoveSnapshot(ctx context.Context, name string) error {
	if _, err := p.loadSnapshot(ctx, name); err != nil {
		return err
	}
	unlock, err := p.lockSnapshot(ctx, name, true)
	if err != nil {
		return err
	}
	trash := p.trashDir()
	if err := os.MkdirAll(filepath.Dir(trash), 0o755); err != nil {
		unlock()
		return err
	}
	err = os.Rename(p.snapshotDir(name), trash)
	if errors.Is(err, os.ErrNotExist) {
		err = errorf(ErrSnapshotNotFound, "no snapshot named %q", name)
	}
	if err == nil {
		err = removeAll(filepath.Join(p.Store, "snapshots", ".retired", name))
		if _, _, ierr := p.invalidatePool(name, time.Time{}, true); ierr != nil && err == nil {
			err = ierr
		}
		_ = os.Remove(p.snapshotPoolDir(name))
	}
	unlock()
	if rerr := removeAll(trash); err == nil {
		err = rerr
	}
	return err
}

type forkLock struct {
	l       *lock.Lock
	pidFile string
}

func (l *forkLock) unlock() {
	if l.pidFile != "" {
		os.Remove(l.pidFile)
	}
	l.l.Unlock()
}

func (l *forkLock) forget() {
	os.Remove(l.pidFile)
	l.l.Remove()
}

func forkKey(name string) string { return strings.ToLower(name) }

func ForkLockName(name string) string { return forkKey(name) + ".lock" }

func (p *Project) lockForkName(name string, exclusive bool) (*forkLock, error) {
	if err := checkName("fork", name); err != nil {
		return nil, err
	}
	dir, err := p.ownDir(".locks", true)
	if err != nil {
		return nil, err
	}
	pidFile := filepath.Join(dir, forkKey(name)+".pid")
	l, err := lock.Try(filepath.Join(dir, ForkLockName(name)), exclusive)
	if errors.Is(err, lock.ErrBusy) {
		if b, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && proc.Alive(pid) {
				return nil, errorf(ErrForkBusy, "fork %q is in use by process %d", name, pid)
			}
		}
		return nil, errorf(ErrForkBusy, "fork %q is in use", name)
	}
	if err != nil {
		return nil, err
	}
	held := &forkLock{l: l}
	if exclusive {
		held.pidFile = pidFile
		writePid(pidFile)
	} else {
		os.Remove(pidFile)
	}
	return held, nil
}

func writePid(path string) {
	os.Remove(path)
	if f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644); err == nil {
		f.WriteString(strconv.Itoa(os.Getpid()))
		f.Close()
	}
}

func (p *Project) lockFork(name string, exclusive bool) (*forkLock, error) {
	if err := p.forkExists(name); err != nil {
		return nil, err
	}
	l, err := p.lockForkName(name, exclusive)
	if err != nil {
		return nil, err
	}
	if ferr := p.forkExists(name); ferr != nil {
		if !exclusive {
			l.unlock()
			if l, _ = p.lockForkName(name, true); l == nil {
				return nil, ferr
			}
		}
		p.letGo(l, name)
		return nil, ferr
	}
	return l, nil
}

func (p *Project) forkExists(name string) error {
	if err := checkName("fork", name); err != nil {
		return err
	}
	dir := p.forkDir(name)
	info, err := os.Lstat(dir)
	if err == nil {
		if !ownDirectory(info) {
			return errorf("fork_not_found", "no fork named %q", name)
		}
		_, err = os.Stat(filepath.Join(dir, "fork.json"))
	}
	if errors.Is(err, os.ErrNotExist) {
		return errorf("fork_not_found", "no fork named %q", name)
	}
	return err
}
