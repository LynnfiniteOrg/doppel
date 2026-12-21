package engine

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func TestWritebackCopies(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"large", "small", "unrelated"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
			t.Fatal(err)
		}
		if name != "small" {
			if err := os.Truncate(path, 16<<20); err != nil {
				t.Fatal(err)
			}
		}
	}
	symlink.Make(t, "large", filepath.Join(dir, "link"))
	names := []string{"missing", "small", "link", ".", "large"}
	calls := 0
	writebackCopies(dir, names, func(f *os.File, size int64) {
		calls++
		if filepath.Base(f.Name()) != "large" || size != 16<<20 {
			t.Fatalf("unexpected writeback for %s (%d bytes)", f.Name(), size)
		}
	})
	if calls != 1 {
		t.Fatalf("got %d writeback requests, want one", calls)
	}
	startSQLiteWriteback(dir, names, false)()
}

func TestSQLiteWrittenWaitsForAChange(t *testing.T) {
	write := func(t *testing.T, path, content string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(content); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name    string
		change  func(t *testing.T, dir string)
		written bool
	}{
		{"nothing", func(*testing.T, string) {}, false},
		// Reading a database in WAL mode creates the log and its index.
		{"read", func(t *testing.T, dir string) {
			write(t, filepath.Join(dir, "large-wal"), "")
			write(t, filepath.Join(dir, "large-shm"), "index")
		}, false},
		{"small database", func(t *testing.T, dir string) {
			write(t, filepath.Join(dir, "small-wal"), "frame")
			write(t, filepath.Join(dir, "small"), "page")
		}, false},
		{"unrelated file", func(t *testing.T, dir string) { write(t, filepath.Join(dir, "unrelated"), "page") }, false},
		{"linked database", func(t *testing.T, dir string) { write(t, filepath.Join(dir, "link-wal"), "frame") }, false},
		{"log", func(t *testing.T, dir string) { write(t, filepath.Join(dir, "large-wal"), "frame") }, true},
		{"journal", func(t *testing.T, dir string) { write(t, filepath.Join(dir, "large-journal"), "header") }, true},
		{"database grows", func(t *testing.T, dir string) { write(t, filepath.Join(dir, "large"), "page") }, true},
		{"database rewritten", func(t *testing.T, dir string) {
			later := time.Now().Add(time.Minute)
			if err := os.Chtimes(filepath.Join(dir, "large"), later, later); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"nested database", func(t *testing.T, dir string) { write(t, filepath.Join(dir, "nested", "large-wal"), "frame") }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "nested"), 0700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"large", "small", "unrelated", filepath.Join("nested", "large")} {
				path := filepath.Join(dir, name)
				write(t, path, "original")
				if name != "small" {
					if err := os.Truncate(path, minWritebackBytes); err != nil {
						t.Fatal(err)
					}
				}
			}
			// An empty log left by the snapshot is no sign of a write.
			write(t, filepath.Join(dir, "nested", "large-wal"), "")
			symlink.Make(t, "unrelated", filepath.Join(dir, "link"))
			names := []string{"missing", "small", "link", ".", "large", filepath.Join("nested", "large")}
			stop := make(chan struct{})
			polls := 0
			written := sqliteWritten(dir, names, stop, func(time.Duration) {
				polls++
				switch polls {
				case 2:
					tc.change(t, dir)
				case 5:
					close(stop)
				}
			})
			if written != tc.written {
				t.Fatalf("written=%v after %d polls, want %v", written, polls, tc.written)
			}
			if want := map[bool]int{true: 2, false: 5}[tc.written]; polls != want {
				t.Fatalf("stopped after %d polls, want %d", polls, want)
			}
		})
	}
	if sqliteWritten(filepath.Join(t.TempDir(), "missing"), []string{"large"}, nil, nil) {
		t.Fatal("reported a write without a state directory")
	}
	if sqliteWritten(t.TempDir(), []string{"large"}, nil, nil) {
		t.Fatal("reported a write without a database")
	}
}

func TestSQLiteWritebackStopsWithoutAWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "large")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, minWritebackBytes); err != nil {
		t.Fatal(err)
	}
	for _, afterWrite := range []bool{true, false} {
		done := make(chan struct{})
		go func() {
			startSQLiteWriteback(dir, []string{"large"}, afterWrite)()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("afterWrite=%v: writeback did not stop", afterWrite)
		}
	}
}
