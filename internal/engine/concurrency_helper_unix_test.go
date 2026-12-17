//go:build !windows

package engine

import "net"

func listenAppSocket(path string) (net.Listener, error) {
	return net.Listen("unix", path)
}
