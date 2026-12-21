package engine

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/state"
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

func walkDirBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, ierr := d.Info(); ierr == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

func newDiskSample() func(string) int64 {
	sizes := make(map[string]int64)
	return func(path string) int64 {
		if size, ok := sizes[path]; ok {
			return size
		}
		size := dirBytes(path)
		sizes[path] = size
		return size
	}
}

// DOPPEL_SQLITE_WRITEBACK selects how large SQLite forks are copied and
// written back on Linux: unset copies the database in parallel ranges where
// that allocates space as an ordinary copy does and asks for writeback once
// the app has written, "1" also preallocates and asks at once, "0" does
// neither.
const (
	writebackAuto = iota
	writebackEager
	writebackOff
)

func sqliteWritebackMode() int {
	switch os.Getenv("DOPPEL_SQLITE_WRITEBACK") {
	case "1":
		return writebackEager
	case "0":
		return writebackOff
	}
	return writebackAuto
}

func forkCloneOptions(stateType string) clone.Options {
	var parallelDir string
	writeback := sqliteWritebackMode()
	if stateType == "sqlite" && writeback != writebackOff {
		parallelDir = "state"
	}
	return clone.Options{
		ParallelCopyDir:     parallelDir,
		ParallelCopyReserve: writeback == writebackEager,
		Skip: func(rel string, d fs.DirEntry) bool {
			slash := filepath.ToSlash(rel)
			if slash == "logs" && d.IsDir() {
				return true
			}
			if !d.IsDir() && (slash == files.ManifestName || slash == stateDumpName) {
				return true
			}
			if stateType == "postgres" && strings.HasPrefix(slash, "state/") {
				return state.SkipPostgresTransient(strings.TrimPrefix(slash, "state/"), d)
			}
			return false
		},
	}
}
