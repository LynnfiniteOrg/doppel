//go:build !windows

package engine

import (
	"context"
	"net"
	"os"
	"path/filepath"
)

const socketNetwork = "unix"

func appSocket() (string, func(), error) {
	dir, err := os.MkdirTemp("", "doppel-")
	if err == nil && len(dir) > 90 {
		os.RemoveAll(dir)
		dir, err = os.MkdirTemp("/tmp", "doppel-")
	}
	if err != nil {
		return "", nil, err
	}
	return filepath.Join(dir, "app.sock"), func() { os.RemoveAll(dir) }, nil
}

func socketExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode()&os.ModeSocket != 0
}

func dialSocket(ctx context.Context, path string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", path)
}
