package engine

import (
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

func startSQLiteWriteback(dir string, databases []string) func() {
	var workers sync.WaitGroup
	workers.Go(func() {
		writebackCopies(dir, databases, func(f *os.File, size int64) {
			_ = unix.SyncFileRange(int(f.Fd()), 0, size, unix.SYNC_FILE_RANGE_WRITE)
		})
	})
	return workers.Wait
}

func writebackCopies(dir string, databases []string, request func(*os.File, int64)) {
	root, err := openStateRoot(dir)
	if err != nil {
		return
	}
	defer root.Close()
	for _, name := range databases {
		info, err := root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() || info.Size() < 16<<20 {
			continue
		}
		f, err := root.OpenFile(name, os.O_RDONLY|unix.O_NONBLOCK, 0)
		if err != nil {
			continue
		}
		if now, err := f.Stat(); err == nil && os.SameFile(info, now) {
			request(f, info.Size())
		}
		f.Close()
	}
}
