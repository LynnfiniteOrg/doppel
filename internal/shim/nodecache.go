package shim

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	NodeCacheDir   = "node-cache"
	nodeCacheLimit = 512 << 20
	nodeCacheTidy  = time.Hour
	nodeCacheStamp = ".tidied"
)

var nodeCacheOnce sync.Once

func prepareNodeCache(shims string) {
	if os.Getenv("DOPPEL_NODE_COMPILE_CACHE") == "0" {
		return
	}
	dir := filepath.Join(shims, NodeCacheDir)
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return
	}
	nodeCacheOnce.Do(func() { TidyNodeCache(dir, nodeCacheLimit, time.Now()) })
}

func TidyNodeCache(dir string, limit int64, now time.Time) {
	stamp := filepath.Join(dir, nodeCacheStamp)
	if info, err := os.Stat(stamp); err == nil && now.Sub(info.ModTime()) < nodeCacheTidy && now.Sub(info.ModTime()) >= 0 {
		return
	}
	if err := os.WriteFile(stamp, nil, 0o600); err != nil {
		return
	}
	_ = os.Chtimes(stamp, now, now)
	type entry struct {
		path string
		size int64
		mod  time.Time
	}
	var entries []entry
	var total int64
	builds, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, b := range builds {
		if !b.IsDir() {
			continue
		}
		sub := filepath.Join(dir, b.Name())
		files, err := os.ReadDir(sub)
		if err != nil {
			continue
		}
		for _, f := range files {
			info, err := f.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			path := filepath.Join(sub, f.Name())
			if strings.Contains(f.Name(), ".") {
				if now.Sub(info.ModTime()) > nodeCacheTidy {
					_ = os.Remove(path)
				}
				continue
			}
			entries = append(entries, entry{path, info.Size(), info.ModTime()})
			total += info.Size()
		}
	}
	if total <= limit {
		return
	}
	slices.SortFunc(entries, func(a, b entry) int { return cmp.Or(a.mod.Compare(b.mod), strings.Compare(a.path, b.path)) })
	for _, e := range entries {
		if total <= limit/2 {
			break
		}
		if os.Remove(e.path) == nil {
			total -= e.size
		}
	}
}
