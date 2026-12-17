package state

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestSkipPostgresTransient(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{
		"PG_VERSION",
		"postmaster.pid",
		"postmaster.opts",
		"base/16384/1234",
		"base/pgsql_tmp/pgsql_tmp123.0",
		"pg_dynshmem/mmap.1",
		"pg_notify/0000",
		"pg_replslot/slot1/state",
		"pg_serial/0000",
		"pg_snapshots/0000",
		"pg_stat_tmp/db_0.stat",
		"pg_subtrans/0000",
		"pgsql_tmp/tmp.0",
		"pg_wal/000000010000000000000001",
	} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	wantSkip := map[string]bool{
		"postmaster.pid":                true,
		"postmaster.opts":               true,
		"base/pgsql_tmp/pgsql_tmp123.0": true,
		"pg_dynshmem/mmap.1":            true,
		"pg_notify/0000":                true,
		"pg_serial/0000":                true,
		"pg_snapshots/0000":             true,
		"pg_stat_tmp/db_0.stat":         true,
		"pg_subtrans/0000":              true,
		"pgsql_tmp/tmp.0":               true,
	}
	wantKeepDirs := map[string]bool{
		"base/pgsql_tmp": true,
		"pg_dynshmem":    true,
		"pg_notify":      true,
		"pg_replslot":    true,
		"pg_serial":      true,
		"pg_snapshots":   true,
		"pg_stat_tmp":    true,
		"pg_subtrans":    true,
		"pgsql_tmp":      true,
	}

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		got := SkipPostgresTransient(rel, d)
		if wantKeepDirs[rel] && got {
			t.Fatalf("must preserve required postgres directory %q", rel)
		}
		if got != wantSkip[rel] {
			t.Fatalf("SkipPostgresTransient(%q, dir=%v) = %v, want %v", rel, d.IsDir(), got, wantSkip[rel])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
