//go:build linux

package cli

import "golang.org/x/sys/unix"

const fdTableSize = 1024

func growFDTable() { go growFDTableNow() }

func fdTableSlot(limit uint64) (int, bool) {
	slots := min(limit, fdTableSize)
	return int(slots) - 1, slots > 64
}

func growFDTableNow() bool {
	var limit unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &limit); err != nil {
		return false
	}
	slot, ok := fdTableSlot(limit.Cur)
	if !ok {
		return false
	}
	for fd := range 3 {
		high, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, slot)
		if err == nil {
			unix.Close(high)
			return true
		}
		if err != unix.EBADF {
			return false
		}
	}
	return false
}
