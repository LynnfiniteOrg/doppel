//go:build unix

package postgres

import (
	"os"
	"syscall"
)

func openRegularReadOnly(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
