package clone

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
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
			err = copyToFile(in, out, int64(len(data)+tc.sizeDelta), 6, reserve)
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
