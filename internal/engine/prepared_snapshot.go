package engine

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/state"
	"github.com/LynnfiniteOrg/doppel/internal/state/adapters"
)

type preparedSnapshot struct {
	name     string
	built    time.Time
	tables   []state.Table
	deferred func() ([]state.Table, error)

	cacheReady <-chan struct{}
	cacheOK    bool
}

func (p *preparedSnapshot) matches(s *SnapshotMeta) bool {
	if p == nil || p.name != s.Name || !p.built.Equal(s.CreatedAt) {
		return false
	}
	if p.cacheReady != nil {
		<-p.cacheReady
		return p.cacheOK
	}
	return true
}

func preparePostgresSnapshot(s *SnapshotMeta, unlock func()) (*preparedSnapshot, func()) {
	var readers atomic.Int32
	readers.Store(2)
	release := func() {
		if readers.Add(-1) == 0 {
			unlock()
		}
	}
	ready := make(chan struct{})
	p := &preparedSnapshot{name: s.Name, built: s.CreatedAt, cacheReady: ready}
	go func() {
		p.tables, p.cacheOK = readStateDump(s.Path, s.State)
		release()
		close(ready)
	}()
	return p, release
}

func (p *preparedSnapshot) full() ([]state.Table, error) {
	if p.deferred != nil {
		return p.deferred()
	}
	return p.tables, nil
}

func tryDelta(s *SnapshotMeta) bool {
	return s.State.Type == "sqlite" && s.DiskBytes >= 128<<10
}

func (p *Project) readDelta(ctx context.Context, s *SnapshotMeta, st state.State, forkDir string) ([]state.Table, []state.Table, bool) {
	d, ok := st.(state.DeltaDumper)
	if !ok {
		return nil, nil, false
	}
	unlock, err := p.lockSnapshot(ctx, s.Name, false)
	if err != nil {
		return nil, nil, false
	}
	defer unlock()
	build, _, err := p.snapshotBuild(s.Name, s.CreatedAt)
	if err != nil {
		return nil, nil, false
	}
	return d.DumpDelta(ctx, filepath.Join(build.Path, "state"), forkDir)
}

func (p *Project) prepareSnapshot(ctx context.Context, snapshot *SnapshotMeta) (*preparedSnapshot, error) {
	if snapshot.State.Type != "sqlite" {
		return nil, nil
	}
	prepared := &preparedSnapshot{name: snapshot.Name, built: snapshot.CreatedAt}
	if tryDelta(snapshot) {
		prepared.deferred = sync.OnceValues(func() ([]state.Table, error) {
			return p.readSnapshotTables(ctx, snapshot)
		})
		return prepared, nil
	}
	var err error
	prepared.tables, err = p.readSnapshotTables(ctx, snapshot)
	if err != nil {
		return nil, err
	}
	return prepared, nil
}

func (p *Project) readSnapshotTables(ctx context.Context, snapshot *SnapshotMeta) ([]state.Table, error) {
	unlock, err := p.lockSnapshot(ctx, snapshot.Name, false)
	if err != nil {
		return nil, err
	}
	defer unlock()
	build, _, err := p.snapshotBuild(snapshot.Name, snapshot.CreatedAt)
	if err != nil {
		return nil, err
	}
	return loadState(ctx, build)
}

func loadState(ctx context.Context, build *SnapshotMeta) ([]state.Table, error) {
	if cached, ok := readStateDump(build.Path, build.State); ok {
		return cached, nil
	}
	st, err := adapters.New(build.State, nil)
	if err != nil {
		return nil, err
	}
	return dumpState(ctx, st, filepath.Join(build.Path, "state"))
}
