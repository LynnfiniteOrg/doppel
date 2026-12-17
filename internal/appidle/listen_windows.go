package appidle

import (
	"crypto/rand"
	"encoding/hex"
	"net"

	"github.com/Microsoft/go-winio"
)

func listen() (net.Listener, string, func(), error) {
	var name [16]byte
	if _, err := rand.Read(name[:]); err != nil {
		return nil, "", nil, err
	}
	path := `\\.\pipe\doppel-control-` + hex.EncodeToString(name[:])
	ln, err := winio.ListenPipe(path, &winio.PipeConfig{InputBufferSize: 64 << 10, OutputBufferSize: 64 << 10})
	if err != nil {
		return nil, "", nil, err
	}
	return ln, path, func() {}, nil
}

func dial(addr string) (net.Conn, error) { return winio.DialPipe(addr, nil) }
