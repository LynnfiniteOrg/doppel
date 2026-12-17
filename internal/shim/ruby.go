package shim

import (
	"bytes"
	_ "embed"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

//go:embed ruby/doppel_shim.rb
var rubyShim []byte

var rubyMu sync.Mutex

func RubyLib(dir string) (string, error) {
	rubyMu.Lock()
	defer rubyMu.Unlock()
	rbDir := filepath.Join(dir, "ruby")
	if err := os.MkdirAll(rbDir, 0o755); err != nil {
		return "", err
	}
	target := filepath.Join(rbDir, "doppel_shim.rb")
	if existing, err := os.ReadFile(target); err != nil || !bytes.Equal(existing, rubyShim) {
		if err := replaceFile(target, ".doppel_shim-*.rb", func(tmp string) error {
			return os.WriteFile(tmp, rubyShim, 0o644)
		}); err != nil {
			return "", err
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
