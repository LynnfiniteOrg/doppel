//go:build linux || darwin

package clock

import (
	"encoding/binary"
	"os"
	"sync/atomic"
	"syscall"
	"unsafe"
)

type file struct {
	f   *os.File
	mem []byte
}

func createFile(path string, ns int64) (*file, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], uint64(ns))
	if _, err := f.WriteAt(b[:], 0); err != nil {
		f.Close()
		return nil, err
	}
	mem, err := syscall.Mmap(int(f.Fd()), 0, 8, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		f.Close()
		return nil, err
	}
	return &file{f: f, mem: mem}, nil
}

func (f *file) store(ns int64) {
	atomic.StoreInt64((*int64)(unsafe.Pointer(&f.mem[0])), ns)
}

func (f *file) close() error {
	err := syscall.Munmap(f.mem)
	if cerr := f.f.Close(); err == nil {
		err = cerr
	}
	return err
}
