package state

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
)

type State interface {
	Init(ctx context.Context, dir string, log io.Writer) error
	Start(ctx context.Context, dir string, log io.Writer) (Running, error)
}

type Running interface {
	Env() map[string]string
	Dump(ctx context.Context) ([]Table, error)
	Stop() error
}

type Table struct {
	Name    string   `json:"name"`
	Key     []string `json:"key"`
	Columns []string `json:"columns,omitempty"`
	Rows    []Row    `json:"rows"`
}

type Row map[string]any

type ReadOnlyDumper interface {
	DumpReadOnly(ctx context.Context, dir string, log io.Writer) ([]Table, error)
}

type DeltaDumper interface {
	DumpDelta(ctx context.Context, beforeDir, afterDir string) (before, after []Table, ok bool)
}

type SnapshotCounter interface {
	SnapshotRows(ctx context.Context, maxCacheBytes int64) map[string]int
}

type LiveDumper interface {
	DumpAndStop(ctx context.Context) (tables []Table, ok bool, err error)
}

type PredicateChecker interface {
	CheckPredicate(ctx context.Context, query, db string) (bool, error)
}

func DumpCopy(ctx context.Context, s State, dir string, log io.Writer) ([]Table, error) {
	if d, ok := s.(ReadOnlyDumper); ok {
		return d.DumpReadOnly(ctx, dir, log)
	}
	return DumpCloned(ctx, s, dir, log)
}

func DumpCloned(ctx context.Context, s State, dir string, log io.Writer) ([]Table, error) {
	tmp, err := os.MkdirTemp("", "doppel-dump-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	work := filepath.Join(tmp, "state")
	if _, err := clone.DirWithOptions(dir, work, clone.Options{AllowOutsideLinks: true}); err != nil {
		return nil, err
	}
	running, err := s.Start(ctx, work, log)
	if err != nil {
		return nil, err
	}
	tables, err := running.Dump(ctx)
	if serr := running.Stop(); err == nil && serr != nil {
		err = fmt.Errorf("stop: %w", serr)
	}
	return tables, err
}

var pgTransientPrefixes = []string{
	"pg_dynshmem/",
	"pg_notify/",
	"pg_serial/",
	"pg_snapshots/",
	"pg_stat_tmp/",
	"pg_subtrans/",
	"pgsql_tmp/",
	"base/pgsql_tmp/",
}

func SkipPostgresTransient(rel string, d fs.DirEntry) bool {
	rel = filepath.ToSlash(rel)
	if !d.IsDir() && (rel == "postmaster.pid" || rel == "postmaster.opts") {
		return true
	}
	for _, prefix := range pgTransientPrefixes {
		if strings.HasPrefix(rel, prefix) {
			return true
		}
	}
	return false
}
