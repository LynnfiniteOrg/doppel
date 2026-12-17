package space

import (
	"encoding/binary"
	"fmt"
	"os"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

func ExpectedMethod(t testing.TB, path string) string {
	t.Helper()
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		t.Fatal(err)
	}
	if unix.ByteSliceToString(st.Fstypename[:]) == "apfs" {
		return "clonefile"
	}
	return "copy"
}

func fileExtents(f *os.File, size int64) (Allocation, error) {
	var out Allocation
	for off := int64(0); off < size; {
		var buf [20]byte
		binary.NativeEndian.PutUint64(buf[4:12], uint64(size-off))
		binary.NativeEndian.PutUint64(buf[12:20], uint64(off))
		_, _, errno := unix.Syscall(unix.SYS_FCNTL, f.Fd(), unix.F_LOG2PHYS_EXT, uintptr(unsafe.Pointer(&buf[0])))
		if errno != 0 {
			return Allocation{}, errno
		}
		n := int64(binary.NativeEndian.Uint64(buf[4:12]))
		physical := int64(binary.NativeEndian.Uint64(buf[12:20]))
		if n <= 0 {
			return Allocation{}, fmt.Errorf("non-progressing extent at %d", off)
		}
		n = min(n, size-off)

		if physical >= 0 {
			out.extents = append(out.extents, extent{uint64(physical), uint64(physical + n)})
		}
		off += n
	}
	return out, nil
}
