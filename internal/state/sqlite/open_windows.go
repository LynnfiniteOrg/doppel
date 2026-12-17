//go:build windows

package sqlite

import (
	"errors"
	"io"
	"os"
	"syscall"
)

const (
	errorSharingViolation = syscall.Errno(32)
	errorLockViolation    = syscall.Errno(33)
)

func openRegularReadOnly(path string) (*os.File, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := syscall.CreateFile(
		p,
		syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil,
		syscall.OPEN_EXISTING,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}

func isTransientJournalOpenErr(err error) bool {
	return errors.Is(err, errorSharingViolation) || errors.Is(err, syscall.ERROR_ACCESS_DENIED)
}

func hasSQLiteExclusiveLock(path string) (bool, error) {
	f, err := openRegularReadOnly(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		if isTransientJournalOpenErr(err) {
			return true, nil
		}
		return false, err
	}
	defer f.Close()
	var buf [1]byte
	for _, off := range []int64{0x40000000, 0x40000002} {
		_, err := f.ReadAt(buf[:], off)
		if err == nil || errors.Is(err, io.EOF) {
			continue
		}
		if errors.Is(err, errorLockViolation) {
			return true, nil
		}
		return false, err
	}
	return false, nil
}
