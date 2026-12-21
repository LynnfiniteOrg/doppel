package engine

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
)

const ephemeralSupported = true

func freeSpace(path string) (avail, total int64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return int64(st.Bavail) * st.Bsize, int64(st.Blocks) * st.Bsize, nil
}

func ownedPrivately(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid() && info.Mode().Perm()&0o077 == 0
}

func copiesOnWrite(src, dstDir string) bool { return clone.CopyOnWrite(src, dstDir) }
