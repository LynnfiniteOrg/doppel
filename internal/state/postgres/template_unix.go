//go:build unix

package postgres

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func templateCacheRoot() (string, bool) {
	uid := os.Getuid()
	dir := os.Getenv("DOPPEL_PG_TEMPLATE_CACHE")
	if dir == "" {
		dir = filepath.Join(os.TempDir(), fmt.Sprintf("doppel-pg-cache-%d", uid))
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", false
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", false
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != uid {
		return "", false
	}
	return dir, true
}

func systemTimezoneIdentity() string {
	if target, err := os.Readlink("/etc/localtime"); err == nil {
		return "link:" + target
	}
	if b, err := os.ReadFile("/etc/localtime"); err == nil {
		sum := sha256.Sum256(b)
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	return ""
}
