package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
	"github.com/LynnfiniteOrg/doppel/internal/lock"
)

const EphemeralDirEnv = "DOPPEL_EPHEMERAL_DIR"

const (
	ephemeralMinHeadroom = 64 << 20
	ephemeralOrphanAge   = time.Minute
)

type ephemeralForks struct {
	mu       sync.Mutex
	dir      string
	held     *lock.Lock
	forks    map[string]string
	inflight int64
	free     func(string) (avail, total int64, err error)
}

func ephemeralHome(root string) string {
	return filepath.Join(root, "doppel-"+strconv.Itoa(os.Getuid()))
}

func storeTag(store string) string {
	sum := sha256.Sum256([]byte(store))
	return hex.EncodeToString(sum[:6])
}

func (p *Project) openEphemeral(snap *SnapshotMeta, keep bool) (*ephemeralForks, string) {
	root := os.Getenv(EphemeralDirEnv)
	if root == "" || keep || snap.State.Type != "sqlite" {
		return nil, ""
	}
	unusable := func(err error) (*ephemeralForks, string) {
		return nil, fmt.Sprintf("%s=%s is not used, so forks stay in the store: %v", EphemeralDirEnv, root, err)
	}
	if !ephemeralSupported {
		return unusable(errors.New("RAM-backed fork directories are supported on Linux only"))
	}
	home, err := ownEphemeralHome(root, true)
	if err != nil {
		return unusable(err)
	}
	sweepEphemeral(home)
	name := storeTag(p.Store) + "-" + randomHex(8)
	held, err := lock.Try(filepath.Join(home, name+".lock"), true)
	if err != nil {
		return unusable(err)
	}
	dir := filepath.Join(home, name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		held.Remove()
		return unusable(err)
	}
	return &ephemeralForks{dir: dir, held: held, forks: map[string]string{}, free: freeSpace}, ""
}

func ownEphemeralHome(root string, create bool) (string, error) {
	if !filepath.IsAbs(root) {
		return "", errors.New("the directory must be an absolute path")
	}
	info, err := os.Stat(root)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", root)
	}
	home := ephemeralHome(root)
	if create {
		if err := os.Mkdir(home, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	info, err = os.Lstat(home)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || !ownedPrivately(info) {
		return "", fmt.Errorf("%s must be a directory that only this user can use (mode 0700)", home)
	}
	return home, nil
}

func (e *ephemeralForks) path(name string) (string, bool) {
	if e == nil {
		return "", false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	path, ok := e.forks[forkKey(name)]
	return path, ok
}

func (p *Project) isEphemeral(name string) bool {
	_, ok := p.ephemeral.path(name)
	return ok
}

func (e *ephemeralForks) reserve(name string, size int64) (string, func(bool)) {
	if e == nil || size <= 0 {
		return "", nil
	}
	need := size + max(size/4, ephemeralMinHeadroom)
	e.mu.Lock()
	defer e.mu.Unlock()
	avail, total, err := e.free(e.dir)
	if err != nil || avail-e.inflight < need+total/10 {
		return "", nil
	}
	e.inflight += size
	path := filepath.Join(e.dir, name)
	return path, func(ok bool) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.inflight -= size
		if ok {
			e.forks[forkKey(name)] = path
		}
	}
}

func (e *ephemeralForks) discard(name string) (trash string, ok bool, err error) {
	if e == nil {
		return "", false, nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	path, ok := e.forks[forkKey(name)]
	if !ok {
		return "", false, nil
	}
	trashes := filepath.Join(e.dir, ".trash")
	if err := os.Mkdir(trashes, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", true, fmt.Errorf("remove fork %q: %w", name, err)
	}
	trash = filepath.Join(trashes, randomHex(8))
	if err := os.Rename(path, trash); err != nil {
		return "", true, moveFailed(name, err)
	}
	delete(e.forks, forkKey(name))
	return trash, true, nil
}

func (e *ephemeralForks) close() {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.forks = map[string]string{}
	if err := os.RemoveAll(e.dir); err != nil {
		e.held.Unlock()
		return
	}
	e.held.Remove()
}

func (p *Project) keepEphemeral(name string) error {
	src, ok := p.ephemeral.path(name)
	if !ok {
		return nil
	}
	l, err := p.lockForkName(name, true)
	if err != nil {
		return err
	}
	dst := filepath.Join(p.forksRoot(), name)
	err = copyEphemeralFork(src, dst)
	if err != nil {
		removeAll(dst)
	}
	trash, _, derr := p.ephemeral.discard(name)
	p.letGo(l, name)
	if derr == nil {
		removeAll(trash)
	}
	if err != nil {
		return fmt.Errorf("fork %q could not be moved from %s to the store, so it was deleted: %w", name, EphemeralDirEnv, err)
	}
	return nil
}

func copyEphemeralFork(src, dst string) error {
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("%s exists", dst)
	}
	meta, err := os.ReadFile(filepath.Join(src, "fork.json"))
	if err != nil {
		return err
	}
	opts := clone.Options{AllowOutsideLinks: true, Skip: func(rel string, d fs.DirEntry) bool {
		return !d.IsDir() && filepath.ToSlash(rel) == "fork.json"
	}}
	if sqliteWritebackMode() != writebackOff {
		opts.ParallelCopyDir = "state"
	}
	if _, err := clone.DirWithOptions(src, dst, opts); err != nil {
		return err
	}
	err = filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil || rel == "fork.json" {
			return err
		}
		return os.Chtimes(filepath.Join(dst, rel), info.ModTime(), info.ModTime())
	})
	if err != nil {
		return err
	}
	tmp := filepath.Join(dst, "fork.json.tmp")
	if err := os.WriteFile(tmp, meta, 0o644); err != nil {
		return err
	}
	return moveAway(tmp, filepath.Join(dst, "fork.json"))
}

func sweepEphemeral(home string) {
	entries, err := os.ReadDir(home)
	if err != nil {
		return
	}
	locks := map[string]bool{}
	for _, e := range entries {
		if name, ok := strings.CutSuffix(e.Name(), ".lock"); ok && e.Type().IsRegular() {
			locks[name] = true
		}
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, ".lock") {
			name = strings.TrimSuffix(name, ".lock")
			l, err := lock.TryExisting(filepath.Join(home, e.Name()))
			if err != nil {
				continue
			}
			if os.RemoveAll(filepath.Join(home, name)) == nil {
				l.Remove()
			} else {
				l.Unlock()
			}
			continue
		}
		if locks[name] || !e.IsDir() {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) >= ephemeralOrphanAge {
			os.RemoveAll(filepath.Join(home, name))
		}
	}
}

func (p *Project) sweepEphemeralDir() {
	root := os.Getenv(EphemeralDirEnv)
	if root == "" || !ephemeralSupported {
		return
	}
	if home, err := ownEphemeralHome(root, false); err == nil {
		sweepEphemeral(home)
	}
}
