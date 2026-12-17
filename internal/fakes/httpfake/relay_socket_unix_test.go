//go:build !windows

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
	sock := filepath.Join(dir, "r.sock")
	if len(sock) > 90 {
		os.RemoveAll(dir)
		dir, err = os.MkdirTemp("/tmp", "dr-")
		if err != nil {
			t.Fatal(err)
		}
		sock = filepath.Join(dir, "r.sock")
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return sock
}
