package shim

import (
	"context"
	"net"

	"github.com/Microsoft/go-winio"
)

func dialTestAppSocket(ctx context.Context, path string) (net.Conn, error) {
	return winio.DialPipeContext(ctx, path)
}
