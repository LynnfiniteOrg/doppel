package clone

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCopyOnWriteMatchesTheClone(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src")
	data := writeTree(t, src, 1<<16)
	dir := t.TempDir()
	reflinks.Clear()
	cow := CopyOnWrite(src, dir)
	method, err := Dir(src, filepath.Join(dir, "a"))
	if err != nil {
		t.Fatal(err)
	}
	checkTree(t, filepath.Join(dir, "a"), data)
	if cow != (method == Reflink) || method != expectedMethod(t, dir) {
		t.Fatalf("probe says %v, clone used %s", cow, method)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".reflink-probe-*")); len(left) != 0 {
		t.Fatalf("probe left %v", left)
	}
	t.Setenv("DOPPEL_CLONE", "copy")
	if CopyOnWrite(src, dir) {
		t.Fatal("DOPPEL_CLONE=copy still clones")
	}
}

func TestFailedReflinkIsRememberedPerFilesystem(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src")
	data := writeTree(t, src, 1<<16)
	dir := t.TempDir()
	if expectedMethod(t, dir) == Reflink {
		t.Skip("the temporary directory clones copy-on-write")
	}
	reflinks.Clear()
	key, ok := filesystemsOf(src, dir)
	if !ok {
		t.Fatal("no filesystem")
	}
	if method, err := Dir(src, filepath.Join(dir, "first")); err != nil || method != Copy {
		t.Fatalf("first clone: %s, %v", method, err)
	}
	if known, ok := reflinks.Load(key); !ok || known.(bool) {
		t.Fatalf("remembered %v, %v", known, ok)
	}
	if _, err := cowDir(src, filepath.Join(dir, "second"), Options{}); err != errUnsupported {
		t.Fatalf("second attempt: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "second")); !os.IsNotExist(err) {
		t.Fatalf("second attempt walked the tree: %v", err)
	}
	if method, err := Dir(src, filepath.Join(dir, "third")); err != nil || method != Copy {
		t.Fatalf("third clone: %s, %v", method, err)
	}
	checkTree(t, filepath.Join(dir, "third"), data)
	elsewhere := "/dev/shm"
	if info, err := os.Stat(elsewhere); err != nil || !info.IsDir() {
		t.Skip("no second filesystem")
	}
	other, ok := filesystemsOf(src, elsewhere)
	if !ok || other.dst == key.dst {
		t.Skip("no second filesystem")
	}
	if _, ok := reflinks.Load(other); ok {
		t.Fatal("another filesystem inherited the failure")
	}
}
