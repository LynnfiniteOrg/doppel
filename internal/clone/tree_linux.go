package clone

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
)

const perDirectoryCopy = true

const (
	treeBatchFiles = 32
	treeBatchBytes = 1 << 20
)

type treeFile struct {
	rel  string
	mode fs.FileMode
}

type treeCopy struct {
	src, dst string
	opts     Options
	bytes    atomic.Int64
	fileErr  atomic.Pointer[error]
	dirErr   atomic.Pointer[error]
	jobs     chan []treeFile
	slots    chan struct{}
	dirs     sync.WaitGroup
}

func copyTree(src, dst string, opts Options) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return copyDir(src, dst, opts)
	}
	if err := os.MkdirAll(dst, info.Mode().Perm()); err != nil {
		return err
	}
	workers := copyWorkerCount()
	t := &treeCopy{src: src, dst: dst, opts: opts, jobs: make(chan []treeFile, 2*workers), slots: make(chan struct{}, workers)}
	var data sync.WaitGroup
	for range max(2, workers/2) {
		data.Go(t.copyData)
	}
	t.dirs.Add(1)
	go t.directory(".")
	t.dirs.Wait()
	close(t.jobs)
	data.Wait()
	if opts.regularBytes != nil {
		*opts.regularBytes += t.bytes.Load()
	}
	if e := t.fileErr.Load(); e != nil {
		return *e
	}
	if e := t.dirErr.Load(); e != nil {
		return *e
	}
	return nil
}

func (t *treeCopy) copyData() {
	for batch := range t.jobs {
		for _, f := range batch {
			if t.fileErr.Load() != nil {
				break
			}
			if err := fillFile(filepath.Join(t.src, f.rel), filepath.Join(t.dst, f.rel), f.mode); err != nil {
				t.fileErr.CompareAndSwap(nil, &err)
			}
		}
	}
}

func fillFile(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func (t *treeCopy) directory(rel string) {
	defer t.dirs.Done()
	t.slots <- struct{}{}
	defer func() { <-t.slots }()
	entries, err := os.ReadDir(filepath.Join(t.src, rel))
	if err != nil {
		t.dirErr.CompareAndSwap(nil, &err)
		return
	}
	var links []string
	var batch []treeFile
	var batchBytes int64
	flush := func() {
		if len(batch) > 0 {
			t.jobs <- batch
			batch, batchBytes = nil, 0
		}
	}
	defer flush()
	for _, d := range entries {
		if t.fileErr.Load() != nil {
			return
		}
		child := filepath.Join(rel, d.Name())
		if shouldSkip(t.opts, child, d) {
			continue
		}
		target := filepath.Join(t.dst, child)
		switch {
		case d.IsDir():
			info, err := d.Info()
			if err == nil {
				err = os.MkdirAll(target, info.Mode().Perm())
			}
			if err != nil {
				t.dirErr.CompareAndSwap(nil, &err)
				continue
			}
			t.dirs.Add(1)
			go t.directory(child)
		case d.Type()&fs.ModeSymlink != 0:
			links = append(links, child)
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				t.fileErr.CompareAndSwap(nil, &err)
				return
			}
			t.bytes.Add(info.Size())
			out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
			if err != nil {
				t.fileErr.CompareAndSwap(nil, &err)
				return
			}
			if err := out.Close(); err != nil {
				t.fileErr.CompareAndSwap(nil, &err)
				return
			}
			if info.Size() != 0 {
				batch = append(batch, treeFile{rel: child, mode: info.Mode().Perm()})
				if batchBytes += info.Size(); len(batch) == treeBatchFiles || batchBytes >= treeBatchBytes {
					flush()
				}
			}
		}
	}
	for _, child := range links {
		link, err := os.Readlink(filepath.Join(t.src, child))
		if err == nil {
			err = os.Symlink(link, filepath.Join(t.dst, child))
		}
		if err != nil {
			t.fileErr.CompareAndSwap(nil, &err)
			return
		}
	}
}
