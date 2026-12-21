package engine

import (
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const minWritebackBytes = 16 << 20

// startSQLiteWriteback asks the kernel to start writing freshly copied
// databases to disk, so that the first synchronization by SQLite does not have
// to write the whole copy while the app waits. With afterWrite the request is
// held back until the app has changed a database or its journal: a run that
// only reads never causes writes which removing the fork would have avoided.
// The returned function ends the wait and must be called.
func startSQLiteWriteback(dir string, databases []string, afterWrite bool) func() {
	stop := make(chan struct{})
	var workers sync.WaitGroup
	workers.Go(func() {
		if afterWrite && !sqliteWritten(dir, databases, stop, time.Sleep) {
			return
		}
		writebackCopies(dir, databases, func(f *os.File, size int64) {
			_ = unix.SyncFileRange(int(f.Fd()), 0, size, unix.SYNC_FILE_RANGE_WRITE)
		})
	})
	return func() {
		close(stop)
		workers.Wait()
	}
}

type fileStamp struct {
	exists  bool
	size    int64
	changed time.Time
}

func stampFile(root *os.Root, name string) fileStamp {
	info, err := root.Lstat(name)
	// SQLite creates an empty log as soon as it reads a database.
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return fileStamp{}
	}
	return fileStamp{exists: true, size: info.Size(), changed: info.ModTime()}
}

// sqliteWritten waits until a copied database of at least 16 MiB, its
// write-ahead log or its rollback journal differs from when the wait began.
// It gives up when stopped and after 30 seconds, by which time the kernel has
// started writing the copy on its own.
func sqliteWritten(dir string, databases []string, stop <-chan struct{}, sleep func(time.Duration)) bool {
	root, err := openStateRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	var watched []string
	for _, name := range databases {
		if info, err := root.Lstat(name); err == nil && info.Mode().IsRegular() && info.Size() >= minWritebackBytes {
			watched = append(watched, name, name+"-wal", name+"-journal")
		}
	}
	if len(watched) == 0 {
		return false
	}
	before := make([]fileStamp, len(watched))
	for i, name := range watched {
		before[i] = stampFile(root, name)
	}
	start := time.Now()
	for {
		select {
		case <-stop:
			return false
		default:
		}
		for i, name := range watched {
			if stampFile(root, name) != before[i] {
				return true
			}
		}
		waited := time.Since(start)
		switch {
		case waited > 30*time.Second:
			return false
		case waited > 2*time.Second:
			sleep(20 * time.Millisecond)
		default:
			sleep(2 * time.Millisecond)
		}
	}
}

func writebackCopies(dir string, databases []string, request func(*os.File, int64)) {
	root, err := openStateRoot(dir)
	if err != nil {
		return
	}
	defer root.Close()
	for _, name := range databases {
		info, err := root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() || info.Size() < minWritebackBytes {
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
