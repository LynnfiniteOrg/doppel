package lock

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenFileCannotBeDeleted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	f, err := open(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err == nil {
		f.Close()
		t.Fatal("a lock file was deleted while it was open: Remove is no longer safe on Windows")
	}
	held, err := os.Stat(path)
	if err != nil {
		t.Fatalf("the open lock file is gone: %v", err)
	}
	now, err := f.Stat()
	if err != nil || !os.SameFile(held, now) {
		t.Fatalf("the path no longer names the open lock file: %v", err)
	}
	f.Close()
	if err := os.Remove(path); err != nil {
		t.Fatalf("delete once it is closed: %v", err)
	}
}

func TestJunctionAtTheLockPathIsRefused(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "lock")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", path, target).CombinedOutput(); err != nil {
		t.Fatalf("make a junction: %v\n%s", err, out)
	}
	defer os.Remove(path)
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.IsDir() || plainFile(info) {
		t.Fatalf("a junction: mode %v, a directory %v, a plain file %v; want neither", info.Mode(), info.IsDir(), plainFile(info))
	}
	for _, try := range []func() (*Lock, error){
		func() (*Lock, error) { return Try(path, true) },
		func() (*Lock, error) { return TryExisting(path) },
	} {
		if l, err := try(); err == nil {
			l.Unlock()
			t.Fatal("a junction was taken for a lock file")
		} else if errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("a junction at the lock's path: %v, want a refusal that says what is wrong", err)
		}
	}
	if left, _ := os.ReadDir(target); len(left) != 0 {
		t.Fatalf("something was made where the junction leads: %v", left)
	}
}
