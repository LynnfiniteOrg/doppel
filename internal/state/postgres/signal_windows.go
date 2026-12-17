//go:build windows

package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"golang.org/x/sys/windows"
)

func signalFast(ctx context.Context, pid int) error {
	if pid <= 0 {
		return errors.New("invalid pid")
	}
	pipePath := fmt.Sprintf(`\\.\pipe\pgsignal_%d`, pid)
	name, err := windows.UTF16PtrFromString(pipePath)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(
		name,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OVERLAPPED,
		0,
	)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)

	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(ev)

	deadline := time.Now().Add(2 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}

	const sigInt = byte(2)
	req := [1]byte{sigInt}
	var written uint32
	if n, err := overlappedIO(ctx, h, ev, deadline, func(ov *windows.Overlapped) error {
		return windows.WriteFile(h, req[:], &written, ov)
	}); err != nil {
		return err
	} else if n != 1 {
		return fmt.Errorf("short pgsignal write: %d", n)
	}

	var ack [1]byte
	var read uint32
	n, err := overlappedIO(ctx, h, ev, deadline, func(ov *windows.Overlapped) error {
		return windows.ReadFile(h, ack[:], &read, ov)
	})
	if err != nil {
		return err
	}
	if n != 1 || ack[0] != sigInt {
		return fmt.Errorf("unexpected pgsignal ack: %v", ack[:n])
	}
	return nil
}

func overlappedIO(ctx context.Context, h, ev windows.Handle, deadline time.Time, start func(*windows.Overlapped) error) (uint32, error) {
	if err := windows.ResetEvent(ev); err != nil {
		return 0, err
	}
	ov := windows.Overlapped{HEvent: ev}
	err := start(&ov)
	if err != nil && !errors.Is(err, windows.ERROR_IO_PENDING) {
		return 0, err
	}
	if errors.Is(err, windows.ERROR_IO_PENDING) {
		for {
			if ctx.Err() != nil {
				cancelOverlapped(h, &ov)
				return 0, ctx.Err()
			}
			rem := time.Until(deadline)
			if rem <= 0 {
				cancelOverlapped(h, &ov)
				return 0, fmt.Errorf("pgsignal pipe timed out: %w", context.DeadlineExceeded)
			}
			waitMs := uint32(min(rem.Milliseconds(), 50))
			if waitMs == 0 {
				waitMs = 1
			}
			st, werr := windows.WaitForSingleObject(ev, waitMs)
			if st == windows.WAIT_OBJECT_0 {
				break
			}
			if st != uint32(windows.WAIT_TIMEOUT) {
				cancelOverlapped(h, &ov)
				if werr != nil {
					return 0, werr
				}
				return 0, fmt.Errorf("pgsignal wait failed: %d", st)
			}
		}
	}
	var n uint32
	if err := windows.GetOverlappedResult(h, &ov, &n, true); err != nil {
		return 0, err
	}
	return n, nil
}

func cancelOverlapped(h windows.Handle, ov *windows.Overlapped) {
	_ = windows.CancelIoEx(h, ov)
	var ignored uint32
	_ = windows.GetOverlappedResult(h, ov, &ignored, true)
}

func signalImmediate(_ context.Context, _ int) error {
	return errors.New("use job termination on windows")
}
