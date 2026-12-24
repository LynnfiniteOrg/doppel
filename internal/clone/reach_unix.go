//go:build !windows

package clone

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func reachable(folder string) bool {
	info, err := os.Lstat(folder)
	if err != nil {
		return !os.IsNotExist(err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return !ok || int(st.Uid) == os.Geteuid() || unix.Access(folder, unix.X_OK) == nil
}
