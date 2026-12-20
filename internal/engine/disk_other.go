//go:build !linux

package engine

import (
	"os"
	"path/filepath"
)

func dirContentsBytes(path string) int64 {
	dir, err := os.Open(path)
	if err != nil {
		return 0
	}
	entries, err := dir.Readdir(-1)
	dir.Close()
	if err != nil {
		return walkDirBytes(path)
	}
	var total int64
	for _, info := range entries {
		if info.Mode().IsRegular() {
			total += info.Size()
		} else if info.IsDir() {
			total += dirContentsBytes(filepath.Join(path, info.Name()))
		}
	}
	return total
}
