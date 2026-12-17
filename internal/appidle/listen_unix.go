//go:build !windows

package appidle

import (
	"net"
	"os"
	"path/filepath"
)

func listen() (net.Listener, string, func(), error) {
	dir, err := os.MkdirTemp("", "doppel-")
	if err == nil && len(dir) > 90 {
		os.RemoveAll(dir)
		dir, err = os.MkdirTemp("/tmp", "doppel-")
	}
	if err != nil {
		return nil, "", nil, err
	}
	path := filepath.Join(dir, "control.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		os.RemoveAll(dir)
		return nil, "", nil, err
	}
	return ln, path, func() { os.RemoveAll(dir) }, nil
}

func dial(addr string) (net.Conn, error) { return net.Dial("unix", addr) }
