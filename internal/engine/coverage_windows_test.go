package engine

import (
	"net"

	"github.com/Microsoft/go-winio"
)

func listenTestAppSocket(path string) (net.Listener, error) {
	return winio.ListenPipe(path, nil)
}
