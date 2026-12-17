//go:build !unix && !windows

package lock

import "os"

func openFile(path string, flag int) (*os.File, error) {
	return os.OpenFile(path, flag, 0o644)
}

func tryLock(f *os.File, exclusive bool) error { return nil }

func unlock(f *os.File) {}

func remove(l *Lock) {
	l.Unlock()
	os.Remove(l.path)
}

func plainFile(info os.FileInfo) bool { return info.Mode().IsRegular() }
