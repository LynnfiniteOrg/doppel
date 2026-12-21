package clone

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
)

type Method string

const (
	Clonefile Method = "clonefile"
	Reflink   Method = "reflink"
	Copy      Method = "copy"
)

type Options struct {
	// ParallelCopyDir names the directory, relative to the source, whose
	// largest file may be copied as parallel ranges when it is 64 MiB to 1 GiB.
	// Without ParallelCopyReserve this happens only where it allocates disk
	// space exactly as an ordinary copy does, and any failure falls back to one.
	ParallelCopyDir string
	// ParallelCopyReserve preallocates the destination of that file first and
	// applies to every filesystem that supports it.
	ParallelCopyReserve bool
	Skip                func(rel string, d fs.DirEntry) bool
	regularBytes        *int64
}

func Dir(src, dst string) (Method, error) {
	return DirWithOptions(src, dst, Options{})
}

func DirWithSize(src, dst string, opts Options) (Method, int64, error) {
	var size int64
	opts.regularBytes = &size
	method, err := DirWithOptions(src, dst, opts)
	return method, size, err
}

func DirWithOptions(src, dst string, opts Options) (Method, error) {
	if _, err := os.Lstat(dst); err == nil {
		return "", fmt.Errorf("clone: %s already exists", dst)
	}
	if os.Getenv("DOPPEL_CLONE") != "copy" {
		method, err := cowDir(src, dst, opts)
		if err == nil {
			return method, nil
		}
		if err != errUnsupported {
			return "", err
		}
		if err := os.RemoveAll(dst); err != nil {
			return "", err
		}
		if opts.regularBytes != nil {
			*opts.regularBytes = 0
		}
	}
	return Copy, copyDir(src, dst, opts)
}

func shouldSkip(opts Options, rel string, d fs.DirEntry) bool {
	return rel != "." && opts.Skip != nil && opts.Skip(rel, d)
}

func walk(src, dst string, opts Options, stopped func() error, file func(src, dst string, info fs.FileInfo) error) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if stopped != nil {
			if err := stopped(); err != nil {
				return err
			}
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if shouldSkip(opts, rel, d) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.MkdirAll(target, info.Mode().Perm())
		case d.Type()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case d.Type().IsRegular():
			if opts.regularBytes != nil {
				*opts.regularBytes += info.Size()
			}
			return file(path, target, info)
		default:
			return nil
		}
	})
}

const copyBufBytes = 128 * 1024

func copyWorkerCount() int {
	return min(16, max(4, runtime.GOMAXPROCS(0)))
}

func copyDir(src, dst string, opts Options) error {
	type dirEntry struct {
		rel, dst string
		mode     fs.FileMode
	}
	type linkEntry struct {
		rel, src, dst string
	}
	type fileEntry struct {
		rel, src, dst string
		mode          fs.FileMode
		size          int64
	}
	var dirs []dirEntry
	var links []linkEntry
	var regFiles []fileEntry
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if shouldSkip(opts, rel, d) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			info, err := d.Info()
			if err != nil {
				return err
			}
			dirs = append(dirs, dirEntry{rel: rel, dst: target, mode: info.Mode().Perm()})
		case d.Type()&fs.ModeSymlink != 0:
			links = append(links, linkEntry{rel: rel, src: path, dst: target})
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			if opts.regularBytes != nil {
				*opts.regularBytes += info.Size()
			}
			regFiles = append(regFiles, fileEntry{rel: rel, src: path, dst: target, mode: info.Mode().Perm(), size: info.Size()})
		}
		return nil
	})
	if err != nil {
		return err
	}

	failedDirs := map[string]bool{}
	isUnderFailedDir := func(rel string) bool {
		if len(failedDirs) == 0 {
			return false
		}
		for cur := filepath.Dir(rel); ; cur = filepath.Dir(cur) {
			if failedDirs[cur] {
				return true
			}
			if cur == "." || cur == string(filepath.Separator) || cur == "" {
				return false
			}
		}
	}

	var firstDirErr error
	for _, d := range dirs {
		if d.rel != "." && isUnderFailedDir(d.rel) {
			failedDirs[d.rel] = true
			continue
		}
		if err := os.MkdirAll(d.dst, d.mode); err != nil {
			if firstDirErr == nil {
				firstDirErr = err
			}
			failedDirs[d.rel] = true
		}
	}

	pending := regFiles
	if len(failedDirs) > 0 {
		pending = slices.DeleteFunc(pending, func(f fileEntry) bool { return isUnderFailedDir(f.rel) })
	}
	slices.SortStableFunc(pending, func(a, b fileEntry) int {
		if a.size > b.size {
			return -1
		}
		if a.size < b.size {
			return 1
		}
		return 0
	})

	workersCount := min(copyWorkerCount(), max(1, len(pending)))
	filesCh := make(chan fileEntry, min(len(pending), workersCount*4))
	var failed atomic.Pointer[error]
	var workers sync.WaitGroup
	for range workersCount {
		workers.Add(1)
		go func() {
			defer workers.Done()
			buf := newWorkerBuf()
			for f := range filesCh {
				if failed.Load() != nil {
					continue
				}
				var ferr error
				if f.size == 0 {
					ferr = createEmptyFile(f.dst, f.mode)
				} else if opts.ParallelCopyDir != "" && f.src == pending[0].src && f.size >= 64<<20 && f.size <= 1<<30 && filepath.Dir(f.rel) == opts.ParallelCopyDir {
					ferr = copyLargeFile(f.src, f.dst, f.mode, f.size, &buf, opts.ParallelCopyReserve)
				} else {
					ferr = copyFileFast(f.src, f.dst, f.mode, &buf)
				}
				if ferr != nil {
					failed.CompareAndSwap(nil, &ferr)
				}
			}
		}()
	}
	for _, f := range pending {
		if failed.Load() != nil {
			break
		}
		filesCh <- f
	}
	close(filesCh)
	workers.Wait()

	if e := failed.Load(); e != nil {
		return *e
	}
	if firstDirErr != nil {
		return firstDirErr
	}
	for _, l := range links {
		if isUnderFailedDir(l.rel) {
			continue
		}
		target, err := os.Readlink(l.src)
		if err != nil {
			return err
		}
		if err := os.Symlink(target, l.dst); err != nil {
			return err
		}
	}
	return nil
}

func createEmptyFile(dst string, mode fs.FileMode) error {
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	return out.Close()
}

func copyFileBuf(src, dst string, mode fs.FileMode, buf []byte) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if runtime.GOOS == "linux" {
		if _, err := io.CopyBuffer(out, in, buf); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	}
	for {
		n, rerr := in.Read(buf)
		if n > 0 {
			for off := 0; off < n; {
				w, werr := out.Write(buf[off:n])
				off += w
				if werr != nil {
					out.Close()
					return werr
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			out.Close()
			return rerr
		}
	}
	return out.Close()
}
