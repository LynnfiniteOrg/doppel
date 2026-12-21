//go:build linux

package appidle

import (
	"sync"
	"syscall"
)

type dirWatch struct {
	mu  sync.Mutex
	fd  int
	buf [4096]byte
}

func watchDir(dir string) *dirWatch {
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		return nil
	}
	const events = syscall.IN_CREATE | syscall.IN_DELETE | syscall.IN_MOVED_FROM | syscall.IN_MOVED_TO |
		syscall.IN_DELETE_SELF | syscall.IN_MOVE_SELF | syscall.IN_ONLYDIR
	if _, err := syscall.InotifyAddWatch(fd, dir, events); err != nil {
		syscall.Close(fd)
		return nil
	}
	return &dirWatch{fd: fd}
}

func (w *dirWatch) changed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fd < 0 {
		return true
	}
	changed := false
	for {
		n, err := syscall.Read(w.fd, w.buf[:])
		switch {
		case n > 0:
			changed = true
		case err == syscall.EINTR:
		case err == syscall.EAGAIN:
			return changed
		default:
			syscall.Close(w.fd)
			w.fd = -1
			return true
		}
	}
}

func (w *dirWatch) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fd >= 0 {
		syscall.Close(w.fd)
		w.fd = -1
	}
}
