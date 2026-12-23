//go:build !linux

package engine

import (
	"os"
	"path/filepath"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
)

func dirBytesAndLinks(root string) (int64, clone.Contents) {
	var found clone.Contents
	total := dirContentsBytes(root, func(path string, err error) {
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			rel = "."
		}
		if err != nil {
			found.CantList(root, rel, err)
		} else {
			found.Links = append(found.Links, rel)
		}
	})
	return total, found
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

func dirContentsBytes(path string, note func(string, error)) int64 {
	dir, err := os.Open(path)
	if err != nil {
		if note != nil {
			note(path, err)
		}
		return 0
	}
	entries, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil {
		if note != nil {
			note(path, err)
		}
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
			total += dirContentsBytes(filepath.Join(path, entry.Name()), note)
		} else if note != nil && clone.IsLink(typ) {
			note(filepath.Join(path, entry.Name()), nil)
		}
	}
	return total
}
