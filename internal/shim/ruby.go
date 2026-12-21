package shim

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

//go:embed ruby/doppel_shim.rb
var rubyShim []byte

//go:embed ruby/loader.rb
var rubyLoaderTemplate []byte

var rubyBodyName, rubyLoader = func() (string, []byte) {
	sum := sha256.Sum256(rubyShim)
	name := "doppel_shim-" + hex.EncodeToString(sum[:6]) + ".rb"
	return name, bytes.ReplaceAll(rubyLoaderTemplate, []byte("@SHIM_BODY@"), []byte(name))
}()

var rubyMu sync.Mutex

func RubyLib(dir string) (string, error) {
	rubyMu.Lock()
	defer rubyMu.Unlock()
	rbDir := filepath.Join(dir, "ruby")
	if err := os.MkdirAll(rbDir, 0o755); err != nil {
		return "", err
	}
	for _, f := range []struct {
		name string
		data []byte
	}{{rubyBodyName, rubyShim}, {"doppel_shim.rb", rubyLoader}} {
		target := filepath.Join(rbDir, f.name)
		if existing, err := os.ReadFile(target); err != nil || !bytes.Equal(existing, f.data) {
			if err := replaceFile(target, ".doppel_shim-*.rb", func(tmp string) error {
				return os.WriteFile(tmp, f.data, 0o644)
			}); err != nil {
				return "", err
			}
		}
	}
	return filepath.Abs(rbDir)
}

func RubyOpt(current string) string {
	const flag = "-rdoppel_shim"
	for _, field := range strings.Fields(current) {
		if field == flag {
			return current
		}
	}
	trimmed := strings.TrimSpace(current)
	if trimmed == "" {
		return flag
	}
	return flag + " " + trimmed
}
