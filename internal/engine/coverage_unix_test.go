//go:build !windows

package engine

import "net"

func listenTestAppSocket(path string) (net.Listener, error) {
	return net.Listen("unix", path)
}
