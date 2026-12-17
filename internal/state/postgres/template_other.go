//go:build !unix

package postgres

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func templateCacheRoot() (string, bool) {
	dir := os.Getenv("DOPPEL_PG_TEMPLATE_CACHE")
	if dir == "" {
		base, err := os.UserCacheDir()
		if err != nil || base == "" {
			return "", false
		}
		dir = filepath.Join(base, "doppel", "pg-template-cache")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", false
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", false
	}
	return dir, true
}

func systemTimezoneIdentity() string {
	name, offset := time.Now().Zone()
	return fmt.Sprintf("%s:%d", name, offset)
}
