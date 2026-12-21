//go:build !linux

package engine

import (
	"os"
	"path/filepath"
)

func dirBytes(root string) int64 {
	info, err := os.Lstat(root)
	if err != nil {
		return 0
	}
	if info.Mode().IsRegular() {
		return info.Size()
	}
	if !info.IsDir() {
		return 0
	}
	return dirContentsBytes(root)
}

func dirContentsBytes(path string) int64 {
	dir, err := os.Open(path)
	if err != nil {
		return 0
	}
	entries, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil {
		return walkDirBytes(path)
	}
	var total int64
	for _, entry := range entries {
		typ := entry.Type()
		if typ.IsRegular() {
			if info, err := entry.Info(); err == nil {
				total += info.Size()
			}
		} else if typ.IsDir() {
			total += dirContentsBytes(filepath.Join(path, entry.Name()))
		}
	}
	return total
}
