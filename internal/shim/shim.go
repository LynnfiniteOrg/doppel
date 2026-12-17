package shim

import (
	"bytes"
	_ "embed"
	"os"
	"path/filepath"
	"strings"
)

//go:embed node.cjs
var node []byte

func NodeOptions(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "node.cjs")
	if existing, err := os.ReadFile(path); err != nil || !bytes.Equal(existing, node) {
		if err := replaceFile(path, ".node-*.cjs", func(tmp string) error { return os.WriteFile(tmp, node, 0o644) }); err != nil {
			return "", err
		}
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(abs)
	return `--require="` + quoted + `"`, nil
}

func replaceFile(path, pattern string, fill func(tmp string) error) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), pattern)
	if err != nil {
		return err
	}
	tmp.Close()
	defer os.Remove(tmp.Name())
	if err := fill(tmp.Name()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
