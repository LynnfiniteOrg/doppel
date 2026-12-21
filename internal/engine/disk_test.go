package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func TestDirBytesRegularFilesOnly(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "sub", "payload")
	if err := os.WriteFile(file, []byte("contents"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{root, file} {
		if got := dirBytes(path); got != 8 {
			t.Fatalf("dirBytes(%q) = %d, want 8", path, got)
		}
	}
	t.Run("links", func(t *testing.T) {
		link := filepath.Join(root, "link")
		symlink.Make(t, file, link)
		symlink.Make(t, root, filepath.Join(root, "sub", "loop"))
		if dirBytes(link) != 0 || dirBytes(root) != 8 {
			t.Fatal("unexpected bytes from a symbolic link")
		}
	})
}

func TestDiskSampleSharesOnlyCurrentMeasurement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "temporary")
	if err := os.WriteFile(path, []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	sample := newDiskSample()
	if sample(dir) != 5 {
		t.Fatal("missing active sibling bytes")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if sample(dir) != 5 || newDiskSample()(dir) != 0 {
		t.Fatal("trackers must agree within one sample and refresh on the next")
	}
}

func TestForkCloneLeavesSeedLogsAtSnapshot(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "snapshot"), filepath.Join(dir, "fork")
	for _, name := range []string{"logs/seed-calls.jsonl", "files/logs/app.log", "state/logs/events.db"} {
		path := filepath.Join(src, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, size, err := clone.DirWithSize(src, dst, forkCloneOptions("sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "logs")); !os.IsNotExist(err) {
		t.Fatalf("unexpected fork logs: %v", err)
	}
	if _, err := os.Stat(filepath.Join(src, "logs", "seed-calls.jsonl")); err != nil {
		t.Fatal(err)
	}
	if want := int64(len("files/logs/app.log") + len("state/logs/events.db")); size != want || walkDirBytes(dst) != want {
		t.Fatalf("cloned %d bytes, want %d including application logs", size, want)
	}
}

func TestForkCloneBytesExcludePostgresTransientFiles(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "snapshot"), filepath.Join(dir, "fork")
	for _, name := range []string{"snapshot.json", "files.manifest.json", stateDumpName, "state/postmaster.pid", "state/pg_stat_tmp/stats", "state/PG_VERSION"} {
		path := filepath.Join(src, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, size, err := clone.DirWithSize(src, dst, forkCloneOptions("postgres"))
	if err != nil {
		t.Fatal(err)
	}
	want := int64(len("snapshot.json") + len("state/PG_VERSION"))
	if got := walkDirBytes(dst); size != want || got != want {
		t.Fatalf("cloned bytes = %d, walked bytes = %d, want %d", size, got, want)
	}
}

func TestForkCloneOptionsSelectRangeCopies(t *testing.T) {
	for _, tc := range []struct {
		env, state, dir string
		reserve         bool
	}{
		{"", "sqlite", "state", false},
		{"1", "sqlite", "state", true},
		{"0", "sqlite", "", false},
		{"yes", "sqlite", "state", false},
		{"", "postgres", "", false},
		{"1", "postgres", "", true},
		{"", "none", "", false},
	} {
		t.Setenv("DOPPEL_SQLITE_WRITEBACK", tc.env)
		opts := forkCloneOptions(tc.state)
		if opts.ParallelCopyDir != tc.dir || opts.ParallelCopyReserve != tc.reserve {
			t.Fatalf("DOPPEL_SQLITE_WRITEBACK=%q, %s: range copies in %q (reserve=%v), want %q (reserve=%v)",
				tc.env, tc.state, opts.ParallelCopyDir, opts.ParallelCopyReserve, tc.dir, tc.reserve)
		}
	}
}
