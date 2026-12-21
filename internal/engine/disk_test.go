package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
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

func TestDirBytesDeepNesting(t *testing.T) {
	root := t.TempDir()
	cur := root
	var want int64
	for i := range 45 {
		cur = filepath.Join(cur, fmt.Sprintf("d%02d", i))
		if err := os.Mkdir(cur, 0o755); err != nil {
			t.Fatal(err)
		}
		data := []byte(fmt.Sprintf("level-%02d", i))
		if err := os.WriteFile(filepath.Join(cur, "f.txt"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		want += int64(len(data))
	}
	if got := dirBytes(root); got != want {
		t.Fatalf("dirBytes(deep) = %d, want %d", got, want)
	}
}

func TestDiskSampleConcurrentDeduplication(t *testing.T) {
	var calls atomic.Int64
	started := make(chan struct{})
	release := make(chan struct{})
	sample := newDiskSampleWith(func(path string) int64 {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		return 42
	})
	var wg sync.WaitGroup
	results := make([]int64, 8)
	for i := range results {
		wg.Go(func() {
			if i > 0 {
				<-started
			}
			results[i] = sample("/same/path")
		})
	}
	<-started
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("underlying measure called %d times, want 1", calls.Load())
	}
	for i, got := range results {
		if got != 42 {
			t.Fatalf("results[%d] = %d, want 42", i, got)
		}
	}
}

func TestPathCoalescerNoStaleCache(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "payload")
	if err := os.WriteFile(file, []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	var c pathCoalescer
	if got := c.measure(dir); got != 5 {
		t.Fatalf("initial measure = %d, want 5", got)
	}
	if err := os.WriteFile(file, []byte("1234567890"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := c.measure(dir); got != 10 {
		t.Fatalf("updated measure = %d, want 10 (must not cache stale size)", got)
	}
}

func TestDiskTrackerParallelSampleAccuracy(t *testing.T) {
	dt := newDiskTracker()
	const n = 12
	forks := make([]string, n)
	temps := make([]string, n)
	for i := range n {
		forks[i] = t.TempDir()
		temps[i] = t.TempDir()
		if err := os.WriteFile(filepath.Join(forks[i], "db"), make([]byte, 1000+i*100), 0o600); err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprintf("fork-%02d", i)
		dt.set(name, dirBytes(forks[i]))
		dt.enterRun(name, forks[i], temps[i])
	}
	for i := range n {
		if err := os.WriteFile(filepath.Join(temps[i], "tmp"), make([]byte, 500), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var want int64
	for i := range n {
		want += int64(1000 + i*100 + 500)
	}
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			name := fmt.Sprintf("fork-%02d", i)
			measure := newDiskSampleWith(dt.coalescer.measure)
			dt.sample(name, dirBytes(forks[i]), dirBytes(temps[i]), measure)
		})
	}
	wg.Wait()
	if got := dt.peakBytes(); got != want {
		t.Fatalf("peakBytes = %d, want %d", got, want)
	}
	dt.leaveRun("fork-00")
	after := dirBytes(forks[0])
	dt.sample("fork-00", after, 0, newDiskSampleWith(dt.coalescer.measure))
	dt.set("fork-00", after)
	if got := dt.peakBytes(); got != want {
		t.Fatalf("peakBytes after unchanged inactive set = %d, want %d", got, want)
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
