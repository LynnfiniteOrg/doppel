//go:build unix

package engine

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveForkWithFilesItCannotDelete(t *testing.T) {
	probe := filepath.Join(t.TempDir(), "ro")
	if err := os.Mkdir(probe, 0o755); err != nil {
		t.Fatal(err)
	}
	probeFile := filepath.Join(probe, "f")
	if err := os.WriteFile(probeFile, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(probe, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(probe, 0o755) })
	if err := os.Remove(probeFile); err == nil {
		t.Skip("this process can delete from a read-only directory")
	}
	ctx := context.Background()
	p, _ := forkStore(t)
	if _, err := p.Fork(ctx, "base", "x"); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(p.forkDir("x"), "files", "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "receipt.txt"), []byte("paid"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	writable := func() {
		filepath.WalkDir(p.Store, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				os.Chmod(path, 0o755)
			}
			return nil
		})
	}
	t.Cleanup(writable)

	err := p.RemoveFork("x")
	if !FilesLeft(err) {
		t.Fatalf("rm of a fork with a file it can't delete: %v, want fork_files_left", err)
	}
	if _, err := os.Stat(p.forkDir("x")); !os.IsNotExist(err) {
		t.Fatalf("the fork still has its name: %v", err)
	}
	if left := storeFiles(t, p, ".trash"); len(left) != 1 {
		t.Fatalf("the files rm couldn't delete should wait in the trash: %v", left)
	}
	if left := storeFiles(t, p, ".locks"); len(left) != 0 {
		t.Fatalf("rm left lock files: %v", left)
	}
	if _, err := p.Fork(ctx, "base", "x"); err != nil {
		t.Fatalf("fork under the removed fork's name: %v", err)
	}
	writable()
	if err := p.RemoveFork("x"); err != nil {
		t.Fatal(err)
	}
	if left := storeFiles(t, p, ".trash"); len(left) != 0 {
		t.Fatalf("the next rm left the trash: %v", left)
	}
}
