//go:build windows

package postgres

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

func renameNoReplace(src, dst string) error {
	if _, err := os.Lstat(dst); err == nil {
		return &os.PathError{Op: "rename", Path: dst, Err: os.ErrExist}
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := os.Rename(src, dst)
		if err == nil {
			return nil
		}
		if _, serr := os.Lstat(dst); serr == nil {
			return &os.PathError{Op: "rename", Path: dst, Err: os.ErrExist}
		}
		if (!errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_ACCESS_DENIED)) || !time.Now().Before(deadline) {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
}
