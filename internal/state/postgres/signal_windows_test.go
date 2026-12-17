//go:build windows

package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

var testPipeSeq atomic.Int32

func TestSignalFastTimesOutOnStalledPipe(t *testing.T) {
	fakePID := 900000000 + os.Getpid()*1000 + int(testPipeSeq.Add(1))
	pipePath := fmt.Sprintf(`\\.\pipe\pgsignal_%d`, fakePID)
	name, err := windows.UTF16PtrFromString(pipePath)
	if err != nil {
		t.Fatal(err)
	}
	server, err := windows.CreateNamedPipe(
		name,
		windows.PIPE_ACCESS_DUPLEX,
		windows.PIPE_TYPE_BYTE|windows.PIPE_WAIT,
		1,
		64,
		64,
		0,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	accepted := make(chan struct{})
	release := make(chan struct{})
	doneServer := make(chan struct{})
	go func() {
		defer close(doneServer)
		if err := windows.ConnectNamedPipe(server, nil); err != nil && !errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
			return
		}
		var buf [1]byte
		var n uint32
		_ = windows.ReadFile(server, buf[:], &n, nil)
		close(accepted)
		<-release
		_ = windows.DisconnectNamedPipe(server)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = signalFast(ctx, fakePID)
	elapsed := time.Since(start)
	close(release)
	select {
	case <-doneServer:
	case <-time.After(2 * time.Second):
		_ = windows.CloseHandle(server)
		t.Fatal("stalled pipe server goroutine did not exit")
	}
	_ = windows.CloseHandle(server)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("signalFast err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed > time.Second {
		t.Fatalf("signalFast took %s to abort stalled pipe, want < 1s", elapsed)
	}
	select {
	case <-accepted:
	default:
		t.Fatal("server never received the signal byte before timeout")
	}
}
