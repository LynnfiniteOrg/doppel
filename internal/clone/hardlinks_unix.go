//go:build !windows

package clone

import (
	"os"
	"syscall"
)

func hardLinks(path string) (uint64, fileID, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, fileID{}, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 1, fileID{}, nil
	}
	return uint64(st.Nlink), fileID{uint64(st.Dev), uint64(st.Ino)}, nil
}

func replaceFile(from, to string) error { return os.Rename(from, to) }
