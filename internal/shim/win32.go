package shim

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

//go:embed win32/doppel.h
var windowsHeader []byte

var headerMu sync.Mutex

func WindowsHeader(dir string) (string, error) {
	headerMu.Lock()
	defer headerMu.Unlock()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "doppel.h")
	if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, windowsHeader) {
		if err := replaceFile(path, ".doppel-*.h", func(tmp string) error {
			return os.WriteFile(tmp, windowsHeader, 0o644)
		}); err != nil {
			return "", err
		}
	}
	return filepath.Abs(path)
}

func WindowsSettings(clock, seed string, stepped bool) string {
	t, err := time.Parse(time.RFC3339Nano, clock)
	if err != nil || t.UTC().Year() < 1601 || seed == "" {
		return ""
	}
	const unixEpochInFiletime = 116_444_736_000_000_000
	ticks := unixEpochInFiletime + t.Unix()*10_000_000 + int64(t.Nanosecond()/100)
	key := sha256.Sum256([]byte("doppel win32\x00" + seed))
	mode := 0
	if stepped {
		mode = 1
	}
	return fmt.Sprintf("%d %x %d", ticks, key[:8], mode)
}
