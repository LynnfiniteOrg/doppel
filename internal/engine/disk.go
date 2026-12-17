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
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return nil
		}
		if d.Type().IsRegular() {
			if info, ierr := d.Info(); ierr == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

func forkCloneOptions(stateType string) clone.Options {
	return clone.Options{
		Skip: func(rel string, d fs.DirEntry) bool {
			slash := filepath.ToSlash(rel)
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
