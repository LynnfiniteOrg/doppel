package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
)

func (p *Project) Fork(ctx context.Context, snapshot, name string) (*ForkMeta, error) {
	if err := checkName("fork", name); err != nil {
		return nil, err
	}
	if _, err := p.loadSnapshot(ctx, snapshot); err != nil {
		return nil, err
	}
	unlock, err := p.lockSnapshot(ctx, snapshot, false)
	if err != nil {
		return nil, err
	}
	defer unlock()
	snap, err := p.LoadSnapshot(snapshot)
	if err != nil {
		return nil, err
	}
	return p.forkSnapshot(snap, name)
}

func (p *Project) forkSnapshot(snap *SnapshotMeta, name string) (*ForkMeta, error) {
	if err := checkName("fork", name); err != nil {
		return nil, err
	}
	dir := p.forkDir(name)
	taken := func() error {
		err := p.forkExists(name)
		if err == nil {
			return errorf(ErrForkExists, "fork %q exists", name)
		}
		if hasCode(err, ErrForkNotFound) {
			return nil
		}
		return err
	}
	if err := taken(); err != nil {
		return nil, err
	}
	l, err := p.lockForkName(name, true)
	if err != nil {
		return nil, err
	}
	if err := taken(); err != nil {
		l.unlock()
		return nil, err
	}
	if _, err := os.Lstat(dir); err == nil {
		p.letGo(l, name)
		return nil, errorf(ErrForkExists, "%s exists and is not a fork (if a fork command that was killed left it, delete it)", dir)
	}
	meta, claimed, stale, staleInputs, staleKnown, err := p.claimPoolEntry(snap, name, dir)
	if err != nil {
		removeAll(dir)
		p.letGo(l, name)
		return nil, err
	}
	if !claimed {
		var size int64
		if p.ephemeral != nil && !copiesOnWrite(snap.Path, filepath.Dir(dir)) {
			if size = snap.DiskBytes; size == 0 {
				size = dirBytes(snap.Path)
			}
		}
		if eph, placed := p.ephemeral.reserve(name, size); placed != nil {
			dir = eph
			meta, err = p.cloneFork(snap, name, dir, stale, staleInputs, staleKnown)
			placed(err == nil)
		} else {
			meta, err = p.cloneFork(snap, name, dir, stale, staleInputs, staleKnown)
		}
	}
	if err != nil {
		removeAll(dir)
		p.letGo(l, name)
		return nil, err
	}
	l.unlock()
	return meta, nil
}

func (p *Project) cloneFork(snap *SnapshotMeta, name, dir string, stale inputs.Staleness, staleInputs []inputs.Change, staleKnown bool) (*ForkMeta, error) {
	start := time.Now()
	method, disk, err := clone.DirWithSize(snap.Path, dir, forkCloneOptions(snap.State.Type))
	if err != nil {
		return nil, snapshotLinkProblem(snap.Name, err)
	}
	if err := os.Remove(filepath.Join(dir, files.ManifestName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := removeStateDump(dir); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	meta := &ForkMeta{
		Name:              name,
		Snapshot:          snap.Name,
		SnapshotCreatedAt: snap.CreatedAt,
		Method:            method,
		CreatedAt:         time.Now().UTC(),
		DiskBytes:         disk,
		InitialDiskBytes:  disk,
		DeltaBytes:        0,
	}
	meta.DurationMS = float64(time.Since(start).Microseconds()) / 1000
	tmp := filepath.Join(dir, "fork.json.tmp")
	if err := writeJSON(tmp, meta); err != nil {
		return nil, err
	}
	if err := moveAway(tmp, filepath.Join(dir, "fork.json")); err != nil {
		return nil, err
	}
	meta.Path = dir
	if staleKnown {
		meta.Stale, meta.StaleInputs = stale, staleInputs
	} else {
		meta.Stale, meta.StaleInputs = p.staleness(snap.Inputs)
	}
	return meta, nil
}
