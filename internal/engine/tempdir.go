package engine

import (
	"crypto/rand"
	"os"
	"path/filepath"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

var tempVars = []string{"TMPDIR", "TEMP", "TMP"}

const TempName = "${TMPDIR}"

func privateTemp(vars map[string]string, recs ...*record.Recorder) (func(), error) {
	var dir string
	for {
		dir = filepath.Join(os.TempDir(), "doppel-tmp-"+rand.Text())
		err := os.Mkdir(dir, 0700)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		break
	}
	for _, k := range tempVars {
		vars[k] = dir
	}
	for _, rec := range recs {
		normalizePath(rec, dir, TempName)
	}
	return func() { os.RemoveAll(dir) }, nil
}
