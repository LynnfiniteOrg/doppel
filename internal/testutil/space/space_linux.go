package space

import (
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
	switch st.Type {
	case unix.BTRFS_SUPER_MAGIC, unix.XFS_SUPER_MAGIC:
		return "reflink"
	}
	return "copy"
}

const (
	fsIocFiemap            = 0xc020660b
	fiemapFlagSync         = 0x1
	fiemapExtentLast       = 0x1
	fiemapExtentUnknown    = 0x2
	fiemapExtentDelalloc   = 0x4
	fiemapExtentEncoded    = 0x8
	fiemapExtentNotAligned = 0x100
	fiemapExtentDataInline = 0x200
)

func fileExtents(f *os.File, size int64) (Allocation, error) {
	type mapping struct {
		Logical, Physical, Length uint64
		Reserved                  [2]uint64
		Flags                     uint32
		Reserved2                 [3]uint32
	}
	var out Allocation
	var start uint64
	for {
		req := struct {
			Start, Length                  uint64
			Flags, Mapped, Count, Reserved uint32
			Extents                        [128]mapping
		}{Start: start, Length: ^uint64(0) - start, Flags: fiemapFlagSync, Count: 128}
		_, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), fsIocFiemap, uintptr(unsafe.Pointer(&req)))
		if errno != 0 {
			return Allocation{}, errno
		}
		if req.Mapped == 0 {
			return out, nil
		}
		if req.Mapped > req.Count {
			return Allocation{}, fmt.Errorf("invalid FIEMAP extent count")
		}
		for _, e := range req.Extents[:req.Mapped] {
			if e.Length == 0 || e.Logical+e.Length <= start {
				return Allocation{}, fmt.Errorf("non-progressing FIEMAP extent")
			}
			if e.Flags&(fiemapExtentUnknown|fiemapExtentDelalloc) != 0 {
				return Allocation{}, fmt.Errorf("unresolved FIEMAP flags %#x", e.Flags)
			}
			if e.Flags&fiemapExtentDataInline != 0 {
				out.private += (e.Length + 4095) &^ uint64(4095)
			} else {
				if e.Flags&(fiemapExtentEncoded|fiemapExtentNotAligned) != 0 {
					return Allocation{}, fmt.Errorf("unusable FIEMAP flags %#x", e.Flags)
				}
				out.extents = append(out.extents, extent{e.Physical, e.Physical + e.Length})
			}
			start = e.Logical + e.Length
			if e.Flags&fiemapExtentLast != 0 {
				return out, nil
			}
		}
	}
}
