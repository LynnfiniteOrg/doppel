package engine

import (
	"os"
	"path/filepath"
	"testing"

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
	wait := startSQLiteWriteback(dir, names)
	wait()
}
