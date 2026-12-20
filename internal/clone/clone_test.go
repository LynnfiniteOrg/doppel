package clone

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/testutil/space"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func expectedMethod(t *testing.T, path string) Method { return Method(space.ExpectedMethod(t, path)) }

func writeTree(t *testing.T, root string, size int) []byte {
	t.Helper()
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "big"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "small"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	symlink.Make(t, "small", filepath.Join(root, "link"))
	return data
}

func checkTree(t *testing.T, root string, data []byte) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(root, "sub", "big"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("big file differs after clone (err %v)", err)
	}
	if link, err := os.Readlink(filepath.Join(root, "link")); err != nil || link != "small" {
		t.Fatalf("symlink not kept: %q %v", link, err)
	}
	info, err := os.Stat(filepath.Join(root, "sub"))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("directory mode not kept: %v %v", info.Mode(), err)
	}
}

func TestDirMatchesFilesystem(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	data := writeTree(t, src, 1<<20)
	method, size, err := DirWithSize(src, filepath.Join(dir, "dst"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(len(data) + len("hello")); size != want {
		t.Fatalf("regular bytes = %d, want %d without counting the link", size, want)
	}
	checkTree(t, filepath.Join(dir, "dst"), data)
	if want := expectedMethod(t, dir); method != want {
		t.Fatalf("method = %s, want %s on this filesystem", method, want)
	}

	if err := os.WriteFile(filepath.Join(dir, "dst", "small"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(src, "small")); string(got) != "hello" {
		t.Fatalf("source changed through clone: %q", got)
	}
}

func TestForcedCopy(t *testing.T) {
	t.Setenv("DOPPEL_CLONE", "copy")
	dir := t.TempDir()
	data := writeTree(t, filepath.Join(dir, "src"), 4096)
	method, err := Dir(filepath.Join(dir, "src"), filepath.Join(dir, "dst"))
	if err != nil {
		t.Fatal(err)
	}
	if method != Copy {
		t.Fatalf("method = %s, want copy", method)
	}
	checkTree(t, filepath.Join(dir, "dst"), data)
}

func TestDirWithOptionsSkip(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	for _, rel := range []string{"keep.txt", "skip.txt", "sub/keep2.txt", "skipdir/nested.txt", "emptydir/skipped.txt"} {
		p := filepath.Join(src, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(rel), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	skip := func(rel string, d fs.DirEntry) bool {
		rel = filepath.ToSlash(rel)
		if rel == "skip.txt" || rel == "skipdir" {
			return true
		}
		return !d.IsDir() && strings.HasPrefix(rel, "emptydir/")
	}
	for _, forceCopy := range []bool{true, false} {
		name := "default"
		if forceCopy {
			name = "copy"
		}
		t.Run(name, func(t *testing.T) {
			if forceCopy {
				t.Setenv("DOPPEL_CLONE", "copy")
			}
			dst := filepath.Join(dir, "dst-"+name)
			_, size, err := DirWithSize(src, dst, Options{Skip: skip})
			if err != nil {
				t.Fatal(err)
			}
			if want := int64(len("keep.txt") + len("sub/keep2.txt")); size != want {
				t.Fatalf("regular bytes = %d, want %d", size, want)
			}
			for _, mustExist := range []string{"keep.txt", "sub/keep2.txt", "emptydir"} {
				if _, err := os.Stat(filepath.Join(dst, filepath.FromSlash(mustExist))); err != nil {
					t.Fatalf("missing %s: %v", mustExist, err)
				}
			}
			for _, mustSkip := range []string{"skip.txt", "skipdir", "emptydir/skipped.txt"} {
				if _, err := os.Stat(filepath.Join(dst, filepath.FromSlash(mustSkip))); !os.IsNotExist(err) {
					t.Fatalf("%s should have been skipped (%v)", mustSkip, err)
				}
			}
		})
	}
}

func TestCopyOfManyFiles(t *testing.T) {
	t.Setenv("DOPPEL_CLONE", "copy")
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	const dirs, files = 20, 25
	for d := range dirs {
		sub := filepath.Join(src, fmt.Sprintf("d%02d", d), "nested")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		for f := range files {
			if err := os.WriteFile(filepath.Join(sub, fmt.Sprintf("f%02d", f)), fmt.Appendf(nil, "%d/%d", d, f), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if method, err := Dir(src, dst); err != nil || method != Copy {
		t.Fatalf("method %s, %v", method, err)
	}
	n := 0
	err := filepath.WalkDir(dst, func(path string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		n++
		rel, _ := filepath.Rel(dst, path)
		want, err := os.ReadFile(filepath.Join(src, rel))
		if err != nil {
			return err
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
			return fmt.Errorf("%s: %q, want %q (%v)", rel, got, want, err)
		}
		return nil
	})
	if err != nil || n != dirs*files {
		t.Fatalf("%d files copied, want %d: %v", n, dirs*files, err)
	}
}

func TestCopyReportsAFailedFile(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	for f := range 40 {
		if err := os.WriteFile(filepath.Join(src, fmt.Sprintf("f%02d", f)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "f17"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := copyDir(src, dst, Options{}); !errors.Is(err, os.ErrExist) {
		t.Fatalf("copy over an existing file: %v, want an error that it exists", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dst, "f17")); string(got) != "mine" {
		t.Fatalf("the existing file was overwritten: %q", got)
	}
}

func TestCopyReportsTheFileNotALaterWalkError(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	if err := os.MkdirAll(filepath.Join(src, "z"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(src, "a"), filepath.Join(src, "z", "inside")} {
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "z"} {
		if err := os.WriteFile(filepath.Join(dst, name), []byte("mine"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	err := copyDir(src, dst, Options{})
	var path *os.PathError
	if !errors.Is(err, os.ErrExist) || !errors.As(err, &path) || filepath.Base(path.Path) != "a" {
		t.Fatalf("copy: %v, want the error that %s exists", err, filepath.Join(dst, "a"))
	}
}

func TestDestinationExists(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, filepath.Join(dir, "src"), 16)
	if err := os.Mkdir(filepath.Join(dir, "dst"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Dir(filepath.Join(dir, "src"), filepath.Join(dir, "dst")); err == nil {
		t.Fatal("expected an error when the destination exists")
	}
}

func TestCloneUsesNoSpace(t *testing.T) {
	dir := t.TempDir()
	if expectedMethod(t, dir) == Copy {
		t.Skip("filesystem has no copy-on-write clones")
	}
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	data := writeTree(t, src, 64<<20)
	method, err := Dir(src, dst)
	if err != nil {
		t.Fatal(err)
	}
	if method != expectedMethod(t, dir) {
		t.Fatalf("clone method = %s", method)
	}
	source := space.Tree(t, src)
	if used := space.Additional(source, space.Tree(t, dst)); used >= 1<<20 {
		t.Fatalf("clone added %d data bytes, want under 1 MB", used)
	}

	noise := filepath.Join(dir, "unrelated")
	before := space.Additional(source, space.Tree(t, dst))
	done := make(chan error, 1)
	go func() {
		f, err := os.Create(noise)
		if err != nil {
			done <- err
			return
		}
		block := bytes.Repeat([]byte{0x7b}, 1<<20)
		for i := 0; i < 16; i++ {
			if _, err = f.Write(block); err != nil {
				break
			}
		}
		if err == nil {
			err = f.Sync()
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		done <- err
	}()
	if during := space.Additional(source, space.Tree(t, dst)); during != before {
		t.Fatalf("concurrent writes changed clone allocation: %d -> %d", before, during)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if after := space.Additional(source, space.Tree(t, dst)); after != before {
		t.Fatalf("unrelated writes changed clone allocation: %d -> %d", before, after)
	}

	f, err := os.OpenFile(filepath.Join(dst, "sub", "big"), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	patch := bytes.Repeat([]byte{0x42}, 4096)
	if _, err := f.WriteAt(patch, 32<<20); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	used := space.Additional(source, space.Tree(t, dst))
	if used < 4096 || used >= 1<<20 {
		t.Fatalf("page mutation added %d data bytes, want 4 KB to 1 MB", used)
	}
	checkTree(t, src, data)

	copied := filepath.Join(dir, "copy")
	if err := os.Mkdir(copied, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copied, "big"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if used := space.Additional(source, space.Tree(t, copied)); used < 64<<20 {
		t.Fatalf("full copy added only %d data bytes", used)
	}
}

func makePostgresShapedTree(b *testing.B, root string, smallCount, medCount, largeCount, largeSize int) {
	b.Helper()
	block := bytes.Repeat([]byte("pgdata0123456789"), 64)
	writeSized := func(path string, size int) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			b.Fatal(err)
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			b.Fatal(err)
		}
		for rem := size; rem > 0; {
			chunk := block
			if len(chunk) > rem {
				chunk = chunk[:rem]
			}
			if _, err := f.Write(chunk); err != nil {
				f.Close()
				b.Fatal(err)
			}
			rem -= len(chunk)
		}
		if err := f.Close(); err != nil {
			b.Fatal(err)
		}
	}
	for i := range smallCount {
		writeSized(filepath.Join(root, "base", "16384", fmt.Sprintf("%d", 1000+i)), 8*1024+(i%8)*4096)
	}
	for i := range medCount {
		writeSized(filepath.Join(root, "base", "16385", fmt.Sprintf("%d", 2000+i)), 128*1024+(i%4)*64*1024)
	}
	for i := range largeCount {
		writeSized(filepath.Join(root, "base", "16386", fmt.Sprintf("%d", 3000+i)), largeSize)
	}
	for i := range 2 {
		writeSized(filepath.Join(root, "pg_wal", fmt.Sprintf("0000000100000000000000%02d", i+1)), 1<<20)
	}
	writeSized(filepath.Join(root, "pg_stat_tmp", "db_0.stat"), 16*1024)
	writeSized(filepath.Join(root, "pg_subtrans", "0000"), 8*1024)
}

func BenchmarkClonePostgresShaped(b *testing.B) {
	cases := []struct {
		name       string
		small      int
		med        int
		large      int
		largeBytes int
	}{
		{"53MB_1310files", 1180, 118, 10, 1 << 20},
		{"200MB_1500files", 1200, 250, 48, 2 << 20},
		{"500MB_1800files", 1300, 400, 98, 4 << 20},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.Setenv("DOPPEL_CLONE", "copy")
			parent := b.TempDir()
			src := filepath.Join(parent, "src")
			makePostgresShapedTree(b, src, tc.small, tc.med, tc.large, tc.largeBytes)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				dst := filepath.Join(parent, fmt.Sprintf("dst-%d", i))
				if _, err := Dir(src, dst); err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				_ = os.RemoveAll(dst)
				b.StartTimer()
			}
		})
	}
}
