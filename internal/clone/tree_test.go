package clone

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func describeTree(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		line := filepath.ToSlash(rel) + " " + info.Mode().String()
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			line += " -> " + link
		case d.Type().IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			line += fmt.Sprintf(" %d %x", len(data), data[:min(len(data), 32)])
			if len(data) > 32 {
				line += fmt.Sprintf("..%x", data[len(data)-32:])
			}
		}
		out = append(out, line)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

func writePostgresShapedTree(t *testing.T, root string) int64 {
	t.Helper()
	var total int64
	write := func(rel string, size int, mode fs.FileMode) {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		data := bytes.Repeat([]byte(rel+"\n"), size/(len(rel)+1)+1)[:size]
		if err := os.WriteFile(path, data, mode); err != nil {
			t.Fatal(err)
		}
		total += int64(size)
	}
	for db := range 4 {
		for f := range 120 {
			size := 0
			switch f % 4 {
			case 1:
				size = 8192
			case 2:
				size = 24576 + f
			case 3:
				size = 300_000 + db*4096
			}
			write(fmt.Sprintf("base/%d/%d", db+1, 1000+f), size, 0o600)
		}
	}
	for f := range 40 {
		write(fmt.Sprintf("global/%d", 1200+f), 8192*(f%3), 0o600)
	}
	write("pg_wal/000000010000000000000001", 1<<20, 0o600)
	write("pg_xact/0000", 8192, 0o600)
	write("PG_VERSION", 3, 0o600)
	write("postgresql.conf", 4096, 0o644)
	write("postmaster.pid", 80, 0o600)
	write("pg_stat_tmp/global.tmp", 512, 0o600)
	for _, dir := range []string{"pg_wal/archive_status", "pg_tblspc", "pg_notify"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(dir)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return total
}

func TestPerDirectoryCopyMatchesOrdinaryCopy(t *testing.T) {
	t.Setenv("DOPPEL_CLONE", "copy")
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	total := writePostgresShapedTree(t, src)
	if err := os.Chmod(filepath.Join(src, "pg_tblspc"), 0o750); err != nil {
		t.Fatal(err)
	}
	if symlink.TryMake("PG_VERSION", filepath.Join(src, "version-link")) {
		if !symlink.TryMake("missing-target", filepath.Join(src, "base", "dangling")) {
			t.Fatal("second symbolic link failed")
		}
	}
	skip := func(rel string, d fs.DirEntry) bool {
		rel = filepath.ToSlash(rel)
		if !d.IsDir() && rel == "postmaster.pid" {
			return true
		}
		return strings.HasPrefix(rel, "pg_stat_tmp/") || d.IsDir() && rel == "pg_notify"
	}
	want := total - 80 - 512

	plain, grouped := filepath.Join(dir, "plain"), filepath.Join(dir, "grouped")
	method, size, err := DirWithSize(src, plain, Options{Skip: skip})
	if err != nil || method != Copy || size != want {
		t.Fatalf("ordinary copy: %s, %d bytes (want %d), %v", method, size, want, err)
	}
	method, size, err = DirWithSize(src, grouped, Options{Skip: skip, PerDirectory: true})
	if err != nil || method != Copy || size != want {
		t.Fatalf("per-directory copy: %s, %d bytes (want %d), %v", method, size, want, err)
	}
	a, b := describeTree(t, plain), describeTree(t, grouped)
	if strings.Join(a, "\n") != strings.Join(b, "\n") {
		t.Fatalf("per-directory copy differs from the ordinary copy:\n%s\n---\n%s", strings.Join(a, "\n"), strings.Join(b, "\n"))
	}
	if len(b) < 500 {
		t.Fatalf("only %d entries were compared", len(b))
	}
	for _, gone := range []string{"postmaster.pid", "pg_notify", "pg_stat_tmp/global.tmp"} {
		if _, err := os.Lstat(filepath.Join(grouped, filepath.FromSlash(gone))); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s was copied: %v", gone, err)
		}
	}
	if info, err := os.Stat(filepath.Join(grouped, "pg_stat_tmp")); err != nil || !info.IsDir() {
		t.Fatalf("directory with only skipped files is missing: %v", err)
	}

	if err := os.WriteFile(filepath.Join(grouped, "base", "1", "1003"), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(src, "base", "1", "1003")); err != nil || len(got) != 300_000 {
		t.Fatalf("source changed through the copy: %d bytes, %v", len(got), err)
	}
}

func TestPerDirectoryCopyKeepsModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permission bits are not kept on Windows")
	}
	t.Setenv("DOPPEL_CLONE", "copy")
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	if err := os.MkdirAll(filepath.Join(src, "private", "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]fs.FileMode{"private/secret": 0o600, "private/inner/empty": 0o640, "public": 0o644} {
		data := []byte(name)
		if strings.HasSuffix(name, "empty") {
			data = nil
		}
		if err := os.WriteFile(filepath.Join(src, filepath.FromSlash(name)), data, mode); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := DirWithOptions(src, dst, Options{PerDirectory: true}); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]fs.FileMode{"private": 0o700, "private/inner": 0o700, "private/secret": 0o600, "private/inner/empty": 0o640, "public": 0o644} {
		info, err := os.Stat(filepath.Join(dst, filepath.FromSlash(name)))
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("%s: mode %v, want %v (%v)", name, info.Mode().Perm(), mode, err)
		}
	}
}

func TestPerDirectoryCopyReportsAFailedFile(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	for d := range 6 {
		sub := filepath.Join(src, fmt.Sprintf("d%d", d))
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		for f := range 40 {
			if err := os.WriteFile(filepath.Join(sub, fmt.Sprintf("f%02d", f)), bytes.Repeat([]byte("x"), 1+f*512), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.MkdirAll(filepath.Join(dst, "d3"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "d3", "f17"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := copyTree(src, dst, Options{})
	var path *os.PathError
	if !errors.Is(err, os.ErrExist) || !errors.As(err, &path) || filepath.Base(path.Path) != "f17" {
		t.Fatalf("copy over an existing file: %v, want an error that f17 exists", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dst, "d3", "f17")); string(got) != "mine" {
		t.Fatalf("the existing file was overwritten: %q", got)
	}
}

func TestPerDirectoryCopyReportsTheFileNotADirectoryError(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	if err := os.MkdirAll(filepath.Join(src, "a-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(src, "a-dir", "inside"), filepath.Join(src, "z")} {
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a-dir", "z"} {
		if err := os.WriteFile(filepath.Join(dst, name), []byte("mine"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	err := copyTree(src, dst, Options{})
	var path *os.PathError
	if !errors.Is(err, os.ErrExist) || !errors.As(err, &path) || filepath.Base(path.Path) != "z" {
		t.Fatalf("copy: %v, want the error that %s exists", err, filepath.Join(dst, "z"))
	}

	onlyDir := filepath.Join(dir, "only-dir")
	if err := os.MkdirAll(onlyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(onlyDir, "a-dir"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := copyTree(src, onlyDir, Options{}); err == nil {
		t.Fatal("a directory that cannot be created was ignored")
	}
	if got, err := os.ReadFile(filepath.Join(onlyDir, "z")); err != nil || string(got) != "x" {
		t.Fatalf("files outside the failed directory were not copied: %q %v", got, err)
	}
}

func BenchmarkPerDirectoryCopy(b *testing.B) {
	for _, tc := range []struct {
		name                 string
		spread, perDirectory bool
	}{
		{"four-databases/shared-queue", true, false},
		{"four-databases/per-directory", true, true},
		{"one-database/shared-queue", false, false},
		{"one-database/per-directory", false, true},
	} {
		spread, perDirectory := tc.spread, tc.perDirectory
		b.Run(tc.name, func(b *testing.B) {
			b.Setenv("DOPPEL_CLONE", "copy")
			parent := b.TempDir()
			src := filepath.Join(parent, "src")
			if spread {
				for db := range 4 {
					makePostgresShapedTree(b, filepath.Join(src, fmt.Sprintf("db%d", db)), 295, 30, 3, 1<<20)
				}
			} else {
				makePostgresShapedTree(b, src, 1180, 118, 10, 1<<20)
			}
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				dst := filepath.Join(parent, fmt.Sprintf("dst-%d", i))
				if _, err := DirWithOptions(src, dst, Options{PerDirectory: perDirectory}); err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				_ = os.RemoveAll(dst)
				b.StartTimer()
			}
		})
	}
}
