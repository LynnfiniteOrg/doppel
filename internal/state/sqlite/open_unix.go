//go:build unix

package sqlite

import (
	"errors"
	"os"
	"syscall"
)

func openRegularReadOnly(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

func isTransientJournalOpenErr(error) bool {
	return false
}

func hasSQLiteExclusiveLock(path string) (bool, error) {
	f, err := openRegularReadOnly(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	raw, err := f.SyscallConn()
	if err != nil {
		return false, err
	}
	var locked bool
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		locked, cerr = checkWriteLock(fd, 0x40000000, 1)
		if cerr != nil || locked {
			return
		}
		locked, cerr = checkWriteLock(fd, 0x40000002, 510)
	}); err != nil {
		return false, err
	}
	return locked, cerr
}
