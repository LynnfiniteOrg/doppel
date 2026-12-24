package clone

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
)

type fileID struct{ volume, index uint64 }

func SeparateHardLinks(root string, files []string) error {
	type found struct {
		names uint64
		id    fileID
	}
	at := make([]found, len(files))
	err := inParallel(len(files), len(files)/256+1, func(i int) (err error) {
		at[i].names, at[i].id, err = hardLinks(filepath.Join(root, files[i]))
		return ignoreMissing(err)
	})
	if err != nil {
		return err
	}
	inside := map[fileID]uint64{}
	for _, f := range at {
		if f.names > 1 {
			inside[f.id]++
		}
	}
	var shared []string
	for i, f := range at {
		if f.names > 1 && f.names > inside[f.id] {
			shared = append(shared, files[i])
		}
	}
	return inParallel(len(shared), len(shared), func(i int) error {
		return ownCopy(filepath.Join(root, shared[i]))
	})
}

func inParallel(jobs, workers int, do func(int) error) error {
	var next atomic.Int64
	var failed atomic.Pointer[error]
	var group sync.WaitGroup
	for range min(8, runtime.GOMAXPROCS(0), workers) {
		group.Go(func() {
			for failed.Load() == nil {
				i := int(next.Add(1) - 1)
				if i >= jobs {
					return
				}
				if err := do(i); err != nil {
					failed.CompareAndSwap(nil, &err)
				}
			}
		})
	}
	group.Wait()
	if err := failed.Load(); err != nil {
		return *err
	}
	return nil
}

func ownCopy(path string) (err error) {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.CreateTemp(filepath.Dir(path), ".doppel-copy-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			out.Close()
			os.Remove(out.Name())
		}
	}()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	in.Close()
	if err := os.Chtimes(out.Name(), info.ModTime(), info.ModTime()); err != nil {
		return err
	}
	if err := os.Chmod(out.Name(), info.Mode().Perm()); err != nil {
		return err
	}
	return replaceFile(out.Name(), path)
}

func ignoreMissing(err error) error {
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
