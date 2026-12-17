package engine

import (
	"context"
	"path/filepath"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/state"
	"github.com/LynnfiniteOrg/doppel/internal/state/adapters"
)

type preparedSnapshot struct {
	name   string
	built  time.Time
	tables []state.Table
}

func (p *preparedSnapshot) matches(s *SnapshotMeta) bool {
	return p != nil && p.name == s.Name && p.built.Equal(s.CreatedAt)
}

func (p *Project) prepareSnapshot(ctx context.Context, snapshot *SnapshotMeta) (*preparedSnapshot, error) {
	if snapshot.State.Type != "sqlite" {
		return nil, nil
	}
	unlock, err := p.lockSnapshot(ctx, snapshot.Name, false)
	if err != nil {
		return nil, err
	}
	defer unlock()
	build, _, err := p.snapshotBuild(snapshot.Name, snapshot.CreatedAt)
	if err != nil {
		return nil, err
	}
	if cached, ok := readStateDump(build.Path, build.State); ok {
		return &preparedSnapshot{name: build.Name, built: build.CreatedAt, tables: cached}, nil
	}
	st, err := adapters.New(build.State, nil)
	if err != nil {
		return nil, err
	}
	tables, err := dumpState(ctx, st, filepath.Join(build.Path, "state"))
	if err != nil {
		return nil, err
	}
	return &preparedSnapshot{name: build.Name, built: build.CreatedAt, tables: tables}, nil
}
