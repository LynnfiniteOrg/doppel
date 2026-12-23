package clone

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSeparateHardLinks(t *testing.T) {
	root := t.TempDir()
	src, outside := filepath.Join(root, "src"), filepath.Join(root, "original")
	if err := os.Mkdir(src, 0o755); err != nil {
		t.Fatal(err)
	}
	pair := filepath.Join(src, "pair")
	for _, path := range []string{outside, pair} {
		if err := os.WriteFile(path, []byte("original"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"one": outside, "two": outside, "pair-2": pair} {
		if err := os.Link(target, filepath.Join(src, link)); err != nil {
			t.Skipf("no hard links here: %v", err)
		}
	}
	if err := os.Chmod(outside, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(outside, 0o644) })
	before, err := os.Stat(outside)
	if err != nil {
		t.Fatal(err)
	}
	_, files, err := FindLinksAndFiles(src)
	if err != nil || len(files) != 4 {
		t.Fatalf("files %q, %v", files, err)
	}
	if err := SeparateHardLinks(src, files); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one", "two"} {
		path := filepath.Join(src, name)
		info, err := os.Stat(path)
		if err != nil || os.SameFile(info, before) || !info.ModTime().Equal(before.ModTime()) || info.Mode() != before.Mode() {
			t.Errorf("%s: %+v, %v", name, info, err)
		}
		if b, _ := os.ReadFile(path); string(b) != "original" {
			t.Errorf("%s holds %q", name, b)
		}
	}
	a, _ := os.Stat(pair)
	b, _ := os.Stat(filepath.Join(src, "pair-2"))
	if !os.SameFile(a, b) {
		t.Error("two names inside the folder were separated")
	}
	if after, err := os.Stat(outside); err != nil || after.Mode() != before.Mode() || !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("the original changed: %v, %v", after, err)
	}
	if left, _ := filepath.Glob(filepath.Join(src, ".doppel-copy-*")); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}
}
