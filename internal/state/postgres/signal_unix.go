//go:build !windows

package postgres

import (
	"context"
	"syscall"
)

func signalFast(_ context.Context, pid int) error {
	if pid <= 0 {
		return syscall.ESRCH
	}
	return syscall.Kill(pid, syscall.SIGINT)
}

func signalImmediate(_ context.Context, pid int) error {
	if pid <= 0 {
		return syscall.ESRCH
	}
	return syscall.Kill(pid, syscall.SIGQUIT)
}
