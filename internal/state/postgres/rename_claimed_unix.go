//go:build unix

package postgres

import (
	"fmt"
	"os"
	"syscall"
)

func renameClaimed(src, dst string) error {
	if err := os.Mkdir(dst, 0o700); err != nil {
		return err
	}
	var err error
	for {
		if err = syscall.Rename(src, dst); err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		_ = os.Remove(dst)
		return fmt.Errorf("publish into claimed dir %s: %v", dst, err)
	}
	return nil
}
