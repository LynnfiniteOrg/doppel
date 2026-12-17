package shim

import (
	"bytes"
	_ "embed"
	"os"
	"path/filepath"
	"strconv"
	"sync"
)

//go:embed python/sitecustomize.py
var pythonSiteCustomize []byte

var pythonMu sync.Mutex

func PythonPath(dir string) (string, error) {
	pythonMu.Lock()
	defer pythonMu.Unlock()
	pyDir := filepath.Join(dir, "python")
	if err := os.MkdirAll(pyDir, 0o755); err != nil {
		return "", err
	}
	target := filepath.Join(pyDir, "sitecustomize.py")
	if existing, err := os.ReadFile(target); err != nil || !bytes.Equal(existing, pythonSiteCustomize) {
		if err := replaceFile(target, ".sitecustomize-*.py", func(tmp string) error {
			return os.WriteFile(tmp, pythonSiteCustomize, 0o644)
		}); err != nil {
			return "", err
		}
	}
	return filepath.Abs(pyDir)
}

func PythonHashSeed(seed string) string {
	var h uint32 = 0x811c9dc5
	for i := 0; i < len(seed); i++ {
		h ^= uint32(seed[i])
		h *= 16777619
	}
	return strconv.FormatUint(uint64(h), 10)
}
