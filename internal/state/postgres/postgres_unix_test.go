//go:build unix

package postgres

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestReadConfSnapshotSkipsFIFO(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "postgresql.conf")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	snap := readConfSnapshot(dir)
	if snap.valid {
		t.Fatal("readConfSnapshot must decline a FIFO postgresql.conf without blocking")
	}
}

func TestRenameClaimedRefusesExistingDir(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "f"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	emptyDst := filepath.Join(root, "empty")
	if err := os.MkdirAll(emptyDst, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := renameClaimed(src, emptyDst); !errors.Is(err, os.ErrExist) {
		t.Fatalf("renameClaimed into existing empty dir = %v, want os.ErrExist", err)
	}
	freshDst := filepath.Join(root, "fresh")
	if err := renameClaimed(src, freshDst); err != nil {
		t.Fatalf("renameClaimed into fresh dir failed: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(freshDst, "f")); err != nil || string(got) != "ok" {
		t.Fatalf("freshDst/f = %q err=%v", got, err)
	}
}
