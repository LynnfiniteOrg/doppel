//go:build linux

package sqlite

import (
	"io"
	"syscall"
)

const fOFDGetLk = 36

func checkWriteLock(fd uintptr, start, length int64) (bool, error) {
	lk := syscall.Flock_t{
		Type:   syscall.F_RDLCK,
		Whence: io.SeekStart,
		Start:  start,
		Len:    length,
	}
	if err := syscall.FcntlFlock(fd, fOFDGetLk, &lk); err != nil {
		if err != syscall.EINVAL {
			return false, err
		}
		lk = syscall.Flock_t{
			Type:   syscall.F_RDLCK,
			Whence: io.SeekStart,
			Start:  start,
			Len:    length,
		}
		if err := syscall.FcntlFlock(fd, syscall.F_GETLK, &lk); err != nil {
			return false, err
		}
	}
	return lk.Type != syscall.F_UNLCK, nil
}
