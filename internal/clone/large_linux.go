package clone

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"runtime"
	"sync"
	"sync/atomic"

	"golang.org/x/sys/unix"
)

var mappedCopies = make(chan struct{}, 2)

var rangeCopies atomic.Int64

func copyLargeFile(src, dst string, mode fs.FileMode, size int64, buf *[]byte, reserve bool) (err error) {
	workers := min(6, runtime.GOMAXPROCS(0)/2)
	if workers < 2 || !reserve && workers < 3 {
		return copyFileFast(src, dst, mode, buf)
	}
	select {
	case mappedCopies <- struct{}{}:
		defer func() { <-mappedCopies }()
	default:
		return copyFileFast(src, dst, mode, buf)
	}

	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_RDWR|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := out.Close(); err == nil {
			err = closeErr
		}
	}()
	if reserve {
		return copyToFile(in, out, size, workers, mapDestination, false)
	}
	if !extendsLikeOrdinaryCopy(int(out.Fd())) {
		_, err = io.Copy(out, in)
		return err
	}
	return copyToFile(in, out, size, workers, mapExtended, true)
}

func extendsLikeOrdinaryCopy(fd int) bool {
	var st unix.Statfs_t
	if err := unix.Fstatfs(fd, &st); err != nil {
		return false
	}
	switch int64(st.Type) {
	case unix.EXT4_SUPER_MAGIC, unix.XFS_SUPER_MAGIC, unix.BTRFS_SUPER_MAGIC, unix.TMPFS_MAGIC:
		return true
	}
	return false
}

func mapDestination(fd int, size int64) ([]byte, error) {
	if err := unix.Fallocate(fd, 0, 0, size); err != nil {
		return nil, err
	}
	return unix.Mmap(fd, 0, int(size), unix.PROT_WRITE, unix.MAP_SHARED)
}

func mapExtended(fd int, size int64) ([]byte, error) {
	if err := unix.Ftruncate(fd, size); err != nil {
		return nil, err
	}
	return unix.Mmap(fd, 0, int(size), unix.PROT_WRITE, unix.MAP_SHARED)
}

func copyToFile(in, out *os.File, size int64, workers int, reserve func(int, int64) ([]byte, error), retry bool) error {
	data, err := reserve(int(out.Fd()), size)
	mapped := err == nil
	if mapped {
		err = readRanges(in, data, workers)
		if unmapErr := unix.Munmap(data); err == nil {
			err = unmapErr
		}
		if err == nil {
			rangeCopies.Add(1)
		}
	}
	if !mapped || err != nil && retry {
		if err := out.Truncate(0); err != nil {
			return err
		}
		_, err = io.Copy(out, in)
	}
	if err != nil {
		return err
	}
	for _, f := range []*os.File{in, out} {
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if info.Size() != size {
			return &os.PathError{Op: "copy", Path: f.Name(), Err: errors.New("file size changed")}
		}
	}
	return nil
}

func readRanges(in *os.File, data []byte, workers int) error {
	var group sync.WaitGroup
	errs := make([]error, workers)
	for i := range workers {
		group.Go(func() {
			lo, hi := int64(i)*int64(len(data))/int64(workers), int64(i+1)*int64(len(data))/int64(workers)
			_, errs[i] = in.ReadAt(data[lo:hi], lo)
		})
	}
	group.Wait()
	return errors.Join(errs...)
}
