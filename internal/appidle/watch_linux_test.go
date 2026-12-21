//go:build linux

package appidle

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDirWatch(t *testing.T) {
	dir := t.TempDir()
	w := watchDir(dir)
	if w == nil {
		t.Skip("the directory can't be watched here")
	}
	defer w.close()
	if w.changed() {
		t.Fatal("changed before anything happened")
	}
	path := filepath.Join(dir, "thread-1")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if !w.changed() {
		t.Fatal("a file was created")
	}
	if w.changed() {
		t.Fatal("changed twice for one file")
	}
	if err := os.Rename(path, filepath.Join(dir, "thread-2")); err != nil {
		t.Fatal(err)
	}
	if !w.changed() || w.changed() {
		t.Fatal("a file was renamed")
	}
	if err := os.Remove(filepath.Join(dir, "thread-2")); err != nil {
		t.Fatal(err)
	}
	if !w.changed() || w.changed() {
		t.Fatal("a file was removed")
	}
	for i := 0; i < 40000; i++ {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
		os.Remove(path)
	}
	if !w.changed() || w.changed() {
		t.Fatal("many files were created and removed")
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if !w.changed() {
		t.Fatal("the directory was removed")
	}
	w.close()
	if !w.changed() || !w.changed() {
		t.Fatal("a closed watch can't tell, and must say so")
	}
}

func TestNoWatchOnWhatIsNotADirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if w := watchDir(path); w != nil {
		w.close()
		t.Fatal("watched a file")
	}
	if w := watchDir(filepath.Join(t.TempDir(), "missing")); w != nil {
		w.close()
		t.Fatal("watched nothing")
	}
}
