//go:build !(linux || darwin)

package clock

import (
	"encoding/binary"
	"os"
)

type file struct{ f *os.File }

func createFile(path string, ns int64) (*file, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	fl := &file{f}
	if err := fl.write(ns); err != nil {
		f.Close()
		return nil, err
	}
	return fl, nil
}

func (f *file) write(ns int64) error {
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], uint64(ns))
	_, err := f.f.WriteAt(b[:], 0)
	return err
}

func (f *file) store(ns int64) { _ = f.write(ns) }

func (f *file) close() error { return f.f.Close() }
