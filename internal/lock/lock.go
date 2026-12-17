package lock

import (
	"errors"
	"fmt"
	"os"
)

var ErrBusy = errors.New("lock: busy")

type Lock struct {
	f    *os.File
	path string
}

func Try(path string, exclusive bool) (*Lock, error) { return try(path, exclusive, true) }

func TryExisting(path string) (*Lock, error) { return try(path, true, false) }

func try(path string, exclusive, create bool) (*Lock, error) {
	for attempt := 1; ; attempt++ {
		f, err := open(path, create)
		if err != nil {
			return nil, err
		}
		named, err := names(path, f)
		if named {
			if err := tryLock(f, exclusive); err != nil {
				f.Close()
				return nil, err
			}
			if named, err = names(path, f); named {
				return &Lock{f: f, path: path}, nil
			}
			unlock(f)
		}
		f.Close()
		if err != nil {
			return nil, err
		}
		if attempt == 100 {
			return nil, fmt.Errorf("lock %s: the path never named the file that was locked, in %d attempts", path, attempt)
		}
	}
}

func open(path string, create bool) (*os.File, error) {
	for attempt := 1; ; attempt++ {
		if info, err := os.Lstat(path); err == nil && !plainFile(info) {
			return nil, notRegular(path)
		}
		f, err := openFile(path, os.O_RDWR)
		if !create || !errors.Is(err, os.ErrNotExist) {
			return f, err
		}
		f, err = openFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL)
		if !errors.Is(err, os.ErrExist) {
			return f, err
		}
		if attempt == 100 {
			return nil, fmt.Errorf("lock %s: neither there to open nor free to make, in %d attempts", path, attempt)
		}
	}
}

func notRegular(path string) error {
	return fmt.Errorf("lock %s: not a regular file", path)
}

func names(path string, f *os.File) (bool, error) {
	held, err := f.Stat()
	if err != nil {
		return false, err
	}
	now, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !plainFile(now) {
		return false, notRegular(path)
	}
	return os.SameFile(held, now), nil
}

func (l *Lock) Unlock() {
	unlock(l.f)
	l.f.Close()
}

func (l *Lock) Remove() { remove(l) }

func Probe(path string, exclusive bool) (bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	if err = tryLock(f, exclusive); errors.Is(err, ErrBusy) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	unlock(f)
	return false, nil
}

func ProbeFile(f *os.File, exclusive bool) (bool, error) {
	err := tryLock(f, exclusive)
	if errors.Is(err, ErrBusy) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	unlock(f)
	return false, nil
}
