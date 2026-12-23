//go:build !linux

package engine

import (
	"os"
	"path/filepath"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
)

// dirBytesAndLinks also lists the links in root, relative to it.
func dirBytesAndLinks(root string) (int64, []string) {
	var links []string
	total := dirContentsBytes(root, func(path string) {
		if rel, err := filepath.Rel(root, path); err == nil {
			links = append(links, rel)
		}
	})
	return total, links
}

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
	return dirContentsBytes(root, nil)
}

func dirContentsBytes(path string, link func(string)) int64 {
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
			total += dirContentsBytes(filepath.Join(path, entry.Name()), link)
		} else if link != nil && clone.IsLink(typ) {
			link(filepath.Join(path, entry.Name()))
		}
	}
	return total
}
