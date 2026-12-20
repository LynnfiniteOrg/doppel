package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/inputs"
	"github.com/LynnfiniteOrg/doppel/internal/lock"
)

const snapshotLockWait = 10 * time.Minute

func (p *Project) lockSnapshot(ctx context.Context, name string, exclusive bool) (func(), error) {
	if err := checkName("snapshot", name); err != nil {
		return nil, err
	}
	dir := filepath.Join(p.Store, "snapshots", ".locks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, name+".lock")
	deadline := time.Now().Add(snapshotLockWait)
	delay := 5 * time.Millisecond
	mode := exclusive
	for {
		l, err := lock.Try(path, mode)
		if err == nil {
			if !mode {
				_, pendingErr := os.Stat(p.publicationFile(name))
				if errors.Is(pendingErr, os.ErrNotExist) {
					return l.Unlock, nil
				}
				l.Unlock()
				if pendingErr != nil {
					return nil, errorf(ErrSnapshotRecoveryFailed, "read snapshot %q publication journal: %v", name, pendingErr)
				}

				mode = true
				continue
			}
			if err := p.recoverPublication(name); err != nil {
				l.Unlock()
				return nil, err
			}
			if exclusive {
				return l.Unlock, nil
			}
			l.Unlock()
			mode = false
			continue
		}
		if !errors.Is(err, lock.ErrBusy) {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, errorf(ErrSnapshotBusy, "snapshot %q stayed in use for %s", name, snapshotLockWait)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
		delay = min(2*delay, 200*time.Millisecond)
	}
}

func (p *Project) lockBuild(ctx context.Context, name string) (func(), error) {
	dir := filepath.Join(p.Store, "snapshots", ".locks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, name+".build")
	delay := 5 * time.Millisecond
	for {
		l, err := lock.Try(path, true)
		if err == nil {
			return l.Unlock, nil
		}
		if !errors.Is(err, lock.ErrBusy) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
		delay = min(2*delay, 200*time.Millisecond)
	}
}

func (p *Project) loadSnapshot(ctx context.Context, name string) (*SnapshotMeta, error) {
	m, err := p.LoadSnapshot(name)
	if err != nil && !hasCode(err, ErrSnapshotNotFound) {
		return m, err
	}
	if err == nil {
		if _, pendingErr := os.Stat(p.publicationFile(name)); errors.Is(pendingErr, os.ErrNotExist) {
			return m, nil
		}
	}

	if _, statErr := os.Stat(filepath.Join(p.Store, "snapshots", ".locks", name+".lock")); statErr != nil {
		return m, err
	}
	unlock, lockErr := p.lockSnapshot(ctx, name, false)
	if lockErr != nil {
		return nil, lockErr
	}
	defer unlock()
	return p.LoadSnapshot(name)
}

func (p *Project) retiredDir(name string, created time.Time) string {
	return filepath.Join(p.Store, "snapshots", ".retired", name, created.UTC().Format("20060102T150405.000000000Z"))
}

type publishMode int

const (
	keepExisting publishMode = iota

	replaceExisting

	replaceUnlessSame
)

func (p *Project) publish(ctx context.Context, name, tmp string, meta *SnapshotMeta, mode publishMode) (bool, error) {
	unlock, err := p.lockSnapshot(ctx, name, true)
	if err != nil {
		return false, err
	}
	defer unlock()
	final := p.snapshotDir(name)
	if _, err := os.Stat(final); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		if err := os.Rename(tmp, final); err != nil {
			return false, err
		}
		_, _, _ = p.invalidatePool(name, meta.CreatedAt, true)
		_ = os.Remove(p.snapshotPoolDir(name))
		return false, nil
	}
	if mode == keepExisting {
		return false, errorf(ErrSnapshotExists, "snapshot %q was built concurrently", name)
	}
	current, err := p.LoadSnapshot(name)
	if mode == replaceUnlessSame {
		if err != nil {
			return false, err
		}
		if current.Inputs != nil && reflect.DeepEqual(current.Inputs, meta.Inputs) {
			return false, errorf(ErrSnapshotExists, "snapshot %q was rebuilt concurrently from the same inputs", name)
		}

		if current.HTTPRecorded {
			return false, errorf(ErrSnapshotStale, "snapshot %q was rebuilt concurrently with HTTP recordings; retry check to use it, refresh explicitly with snapshot %s --replace --record, or pass --allow-stale", name, name)
		}
	}

	retired := filepath.Join(p.Store, "snapshots", ".retired", name, filepath.Base(p.trashDir()))
	if err == nil {
		retired = p.retiredDir(name, current.CreatedAt)
	}
	if err := os.MkdirAll(filepath.Dir(retired), 0o755); err != nil {
		return false, err
	}
	if err := p.recordPublication(name, filepath.Base(retired)); err != nil {
		return false, err
	}
	if err := os.Rename(final, retired); err != nil {
		os.Remove(p.publicationFile(name))
		return false, fmt.Errorf("retire the old build of snapshot %q: %w", name, err)
	}
	if err := os.Rename(tmp, final); err != nil {
		if rerr := os.Rename(retired, final); rerr != nil {
			return false, fmt.Errorf("publish snapshot %q: %w (and restoring the old build: %v)", name, err, rerr)
		}
		os.Remove(p.publicationFile(name))
		return false, err
	}
	_, _, _ = p.invalidatePool(name, meta.CreatedAt, true)
	_ = os.Remove(p.snapshotPoolDir(name))
	return true, os.Remove(p.publicationFile(name))
}

func (p *Project) publicationFile(name string) string {
	return filepath.Join(p.Store, "snapshots", ".locks", name+".pending.json")
}

type snapshotPublication struct {
	Retired string `json:"retired"`
}

func (p *Project) recordPublication(name, retired string) error {
	file := p.publicationFile(name)
	tmp, err := os.CreateTemp(filepath.Dir(file), ".publication-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	err = json.NewEncoder(tmp).Encode(snapshotPublication{Retired: retired})
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}

func (p *Project) recoverPublication(name string) error {
	var journal snapshotPublication
	file := p.publicationFile(name)
	err := readJSON(file, &journal)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	fail := func(err error) error {
		return errorf(ErrSnapshotRecoveryFailed, "recover snapshot %q publication: %v", name, err)
	}
	if err != nil {
		return fail(err)
	}
	if journal.Retired == "" || journal.Retired == "." || journal.Retired == ".." || strings.ContainsAny(journal.Retired, "/\\\x00") {
		return fail(fmt.Errorf("invalid retired build in publication journal"))
	}
	current := p.snapshotDir(name)
	if _, err := os.Stat(current); errors.Is(err, os.ErrNotExist) {
		retired := filepath.Join(p.Store, "snapshots", ".retired", name, journal.Retired)
		if err := os.Rename(retired, current); err != nil {
			return fail(err)
		}
	} else if err != nil {
		return fail(err)
	}
	if err := os.Remove(file); err != nil {
		return fail(err)
	}
	return nil
}

func (p *Project) recoverPublications(ctx context.Context) error {
	entries, err := os.ReadDir(filepath.Join(p.Store, "snapshots", ".locks"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ".pending.json")
		if !ok {
			continue
		}
		unlock, err := p.lockSnapshot(ctx, name, true)
		if err != nil {
			return err
		}
		unlock()
	}
	return nil
}

func (p *Project) trashDir() string {
	token := make([]byte, 8)
	rand.Read(token)
	return filepath.Join(p.Store, "snapshots", ".retired", ".trash-"+hex.EncodeToString(token))
}

func (p *Project) snapshotBuild(name string, made time.Time) (meta *SnapshotMeta, current bool, err error) {
	s, err := p.LoadSnapshot(name)
	if err == nil && (made.IsZero() || s.CreatedAt.Equal(made)) {
		return s, true, nil
	}
	if !made.IsZero() {
		var r SnapshotMeta
		dir := p.retiredDir(name, made)
		if readJSON(filepath.Join(dir, "snapshot.json"), &r) == nil && r.CreatedAt.Equal(made) {
			r.Path = dir
			return &r, false, nil
		}
	}
	if err != nil {
		return nil, false, err
	}
	return nil, false, errorf(ErrSnapshotChanged, "snapshot %q was rebuilt after the fork was made from it, and the build it came from is gone", name)
}

func (p *Project) forkBuild(fork string) (name string, made time.Time, ok bool) {
	var m ForkMeta
	if readJSON(filepath.Join(p.forkDir(fork), "fork.json"), &m) != nil {
		return "", time.Time{}, false
	}
	made = m.SnapshotCreatedAt
	if made.IsZero() {
		var copied SnapshotMeta
		if readJSON(filepath.Join(p.forkDir(fork), "snapshot.json"), &copied) == nil {
			made = copied.CreatedAt
		}
	}
	return m.Snapshot, made, true
}

func (p *Project) collectRetired() {
	root := filepath.Join(p.Store, "snapshots", ".retired")
	names, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, name := range names {
		if strings.HasPrefix(name.Name(), ".trash-") {
			os.RemoveAll(filepath.Join(root, name.Name()))
			continue
		}
		if name.IsDir() && checkName("snapshot", name.Name()) == nil {
			p.collectRetiredBuilds(name.Name())
		}
	}
}

func (p *Project) collectRetiredBuilds(name string) {
	l, err := lock.Try(filepath.Join(p.Store, "snapshots", ".locks", name+".lock"), true)
	if err != nil {
		return
	}
	defer l.Unlock()
	if err := p.recoverPublication(name); err != nil {
		return
	}
	dir := filepath.Join(p.Store, "snapshots", ".retired", name)
	builds, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	used := map[string]bool{}
	forks, err := os.ReadDir(filepath.Join(p.Store, "forks"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return
	}

	for _, fork := range forks {
		if !fork.IsDir() || strings.HasPrefix(fork.Name(), ".") {
			continue
		}
		if snapshot, made, ok := p.forkBuild(fork.Name()); ok && snapshot == name && !made.IsZero() {
			used[p.retiredDir(snapshot, made)] = true
		}
	}
	for _, build := range builds {
		path := filepath.Join(dir, build.Name())
		if !used[path] {
			os.RemoveAll(path)
		}
	}
}

func (p *Project) staleness(snapshot *inputs.Fingerprint) (inputs.Staleness, []inputs.Change) {
	if snapshot == nil {
		return inputs.Unknown, nil
	}
	project, _, err := p.fingerprint()
	if err != nil {
		return inputs.Unknown, nil
	}
	return inputs.Check(snapshot, project)
}

func (p *Project) fingerprint() (*inputs.Fingerprint, []string, error) {
	return p.inputDigests.Compute(p.Config, p.Store)
}

func staleWarning(snapshot string, changes []inputs.Change) string {
	return fmt.Sprintf("snapshot %s is stale (%s); rebuild it with doppel snapshot %s --replace", snapshot, inputs.Summary(changes), snapshot)
}
