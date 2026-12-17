package engine

import (
	"net"

	"github.com/Microsoft/go-winio"
)

func listenAppSocket(path string) (net.Listener, error) {
	return winio.ListenPipe(path, nil)
}
