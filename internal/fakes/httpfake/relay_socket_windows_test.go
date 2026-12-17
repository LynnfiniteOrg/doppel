//go:build windows

package httpfake

import (
	"os"
	"path/filepath"
	"testing"
)

func relaySocketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "r.sock")
}
