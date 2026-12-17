package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

const socketNetwork = "pipe"

var waitNamedPipe = windows.NewLazySystemDLL("kernel32.dll").NewProc("WaitNamedPipeW")

func appSocket() (string, func(), error) {
	var name [16]byte
	if _, err := rand.Read(name[:]); err != nil {
		return "", nil, err
	}
	return `\\.\pipe\doppel-` + hex.EncodeToString(name[:]), func() {}, nil
}

func socketExists(path string) bool {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	r, _, callErr := waitNamedPipe.Call(uintptr(unsafe.Pointer(p)), 1)
	return r != 0 || callErr == windows.ERROR_SEM_TIMEOUT || callErr == windows.ERROR_PIPE_BUSY
}

func dialSocket(ctx context.Context, path string) (net.Conn, error) {
	return winio.DialPipeContext(ctx, path)
}
