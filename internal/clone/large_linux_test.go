package clone

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

func TestCopyToMappedFile(t *testing.T) {
	data := bytes.Repeat([]byte("Irregular lengths across pages."), 731)
	dir := t.TempDir()
	src := filepath.Join(dir, "source")
	if err := os.WriteFile(src, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		sizeDelta int
		allocErr  error
		writeOnly bool
	}{
		{"uneven", 0, nil, false},
		{"no_fallocate", 0, unix.EOPNOTSUPP, false},
		{"no_reservation", 0, unix.ENOSPC, false},
		{"no_mmap", 0, nil, true},
		{"short", -5, nil, false},
		{"long", 5, nil, false},
		{"short_fallback", 5, unix.EOPNOTSUPP, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, err := os.Open(src)
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			dst := filepath.Join(dir, tc.name)
			access := os.O_RDWR
			if tc.writeOnly {
				access = os.O_WRONLY
			}
			out, err := os.OpenFile(dst, access|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer out.Close()
			reserve := mapDestination
			if tc.allocErr != nil {
				reserve = func(int, int64) ([]byte, error) { return nil, tc.allocErr }
			}
			err = copyToFile(in, out, int64(len(data)+tc.sizeDelta), 6, reserve, false)
			if tc.sizeDelta != 0 {
				if err == nil {
					t.Fatal("accepted size change")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(dst)
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("incorrect copy: size=%d, error=%v", len(got), err)
			}
		})
	}
}

func TestMappedCopyTruncatedDestination(t *testing.T) {
	dir := t.TempDir()
	in, err := os.CreateTemp(dir, "src")
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	const size = 128 << 10
	if _, err := in.Write(make([]byte, size)); err != nil {
		t.Fatal(err)
	}
	out, err := os.CreateTemp(dir, "dst")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	data, err := mapDestination(int(out.Fd()), size)
	if err != nil {
		t.Skipf("mapping unsupported: %v", err)
	}
	defer unix.Munmap(data)
	if err := out.Truncate(0); err != nil {
		t.Fatal(err)
	}
	if err := readRanges(in, data, 6); !errors.Is(err, unix.EFAULT) {
		t.Fatalf("read into truncated mapping: %v", err)
	}
}

func TestExtendedMappingCopiesWithoutPreallocating(t *testing.T) {
	data := bytes.Repeat([]byte("Irregular lengths across pages."), 4099)
	dir := t.TempDir()
	src := filepath.Join(dir, "source")
	if err := os.WriteFile(src, data, 0600); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(filepath.Join(dir, "copy"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	before := rangeCopies.Load()
	if err := copyToFile(in, out, int64(len(data)), 5, mapExtended, true); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out.Name())
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("incorrect copy: size=%d, error=%v", len(got), err)
	}
	if rangeCopies.Load() != before+1 {
		t.Skip("this filesystem does not map the destination")
	}
}

// A range that cannot be written fails the read instead of raising a signal.
// The default path must then produce a complete ordinary copy.
func TestFailedRangeCopyFallsBackToOrdinaryCopy(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), 16<<10)
	dir := t.TempDir()
	src := filepath.Join(dir, "source")
	if err := os.WriteFile(src, data, 0600); err != nil {
		t.Fatal(err)
	}
	open := func(name string) (*os.File, *os.File) {
		in, err := os.Open(src)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { in.Close() })
		out, err := os.OpenFile(filepath.Join(dir, name), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { out.Close() })
		return in, out
	}
	mapped := false
	lost := func(fd int, size int64) ([]byte, error) {
		mapping, err := mapExtended(fd, size)
		if err != nil {
			return nil, err
		}
		mapped = true
		// Pages beyond the end of the file cannot be faulted in.
		return mapping, unix.Ftruncate(fd, size/2)
	}
	in, out := open("retried")
	before := rangeCopies.Load()
	if err := copyToFile(in, out, int64(len(data)), 4, lost, true); err != nil {
		t.Fatal(err)
	}
	if !mapped {
		t.Skip("this filesystem does not map the destination")
	}
	if rangeCopies.Load() != before {
		t.Fatal("counted a failed range copy")
	}
	got, err := os.ReadFile(out.Name())
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("incorrect fallback copy: size=%d, error=%v", len(got), err)
	}

	in, out = open("reserved")
	if err := copyToFile(in, out, int64(len(data)), 4, lost, false); !errors.Is(err, unix.EFAULT) {
		t.Fatalf("copy into a lost reservation: %v", err)
	}
}

func TestDirCopiesLargestStateFileInRanges(t *testing.T) {
	if runtime.GOMAXPROCS(0) < 6 {
		t.Skip("range copies need six processors")
	}
	t.Setenv("DOPPEL_CLONE", "copy")
	src, dst := filepath.Join(t.TempDir(), "src"), filepath.Join(t.TempDir(), "dst")
	if err := os.MkdirAll(filepath.Join(src, "state", "nested"), 0755); err != nil {
		t.Fatal(err)
	}
	// Distinct content in every page shows a misplaced range.
	const size = 64<<20 + 4096 + 123
	page := make([]byte, 4096)
	large, err := os.Create(filepath.Join(src, "state", "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.New()
	for written := 0; written < size; written += len(page) {
		for i := range page {
			page[i] = byte(written>>12) ^ byte(written>>20) ^ byte(i)
		}
		n := min(len(page), size-written)
		if _, err := io.MultiWriter(large, want).Write(page[:n]); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(large.Chmod(0640), large.Close()); err != nil {
		t.Fatal(err)
	}
	small := map[string]string{"state/app.db-wal": "wal", "state/nested/other.db": "nested", "fork.txt": "outside"}
	for name, content := range small {
		if err := os.WriteFile(filepath.Join(src, filepath.FromSlash(name)), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, reserve := range []bool{false, true} {
		target := dst
		if reserve {
			target += "-reserved"
		}
		before := rangeCopies.Load()
		method, copied, err := DirWithSize(src, target, Options{ParallelCopyDir: "state", ParallelCopyReserve: reserve})
		if err != nil || method != Copy {
			t.Fatalf("reserve=%v: method=%q, error=%v", reserve, method, err)
		}
		if want := int64(size + len("wal") + len("nested") + len("outside")); copied != want {
			t.Fatalf("reserve=%v: copied %d bytes, want %d", reserve, copied, want)
		}
		if ranges := rangeCopies.Load() - before; ranges > 1 {
			t.Fatalf("reserve=%v: %d files copied in ranges, want only the largest", reserve, ranges)
		} else if ranges == 0 && !reserve {
			var st unix.Statfs_t
			if unix.Statfs(target, &st) == nil && int64(st.Type) == unix.EXT4_SUPER_MAGIC {
				t.Fatal("the largest state file on ext4 was not copied in ranges")
			}
		}
		f, err := os.Open(filepath.Join(target, "state", "app.db"))
		if err != nil {
			t.Fatal(err)
		}
		got := sha256.New()
		n, err := io.Copy(got, f)
		f.Close()
		if err != nil || n != size || !bytes.Equal(got.Sum(nil), want.Sum(nil)) {
			t.Fatalf("reserve=%v: copied database differs: size=%d, error=%v", reserve, n, err)
		}
		info, err := os.Stat(filepath.Join(target, "state", "app.db"))
		if err != nil || info.Mode().Perm() != 0640 {
			t.Fatalf("reserve=%v: mode=%v, error=%v", reserve, info.Mode(), err)
		}
		for name, content := range small {
			b, err := os.ReadFile(filepath.Join(target, filepath.FromSlash(name)))
			if err != nil || string(b) != content {
				t.Fatalf("reserve=%v: %s=%q, error=%v", reserve, name, b, err)
			}
		}
	}
}
