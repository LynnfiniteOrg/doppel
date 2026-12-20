package engine

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func dirContentsBytes(path string) int64 {
	dir, err := os.Open(path)
	if err != nil {
		return 0
	}
	names, err := dir.Readdirnames(-1)
	if err != nil {
		dir.Close()
		return walkDirBytes(path)
	}
	var total int64
	var dirs []string
	var stat unix.Stat_t
	fd := int(dir.Fd())
	for _, name := range names {
		if unix.Fstatat(fd, name, &stat, unix.AT_SYMLINK_NOFOLLOW) != nil {
			continue
		}
		switch stat.Mode & unix.S_IFMT {
		case unix.S_IFREG:
			total += stat.Size
		case unix.S_IFDIR:
			dirs = append(dirs, name)
		}
	}
	dir.Close()
	for _, name := range dirs {
		total += dirContentsBytes(filepath.Join(path, name))
	}
	return total
}
