package clone

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
)

// fileID tells whether two names are hard links to one file.
type fileID struct{ volume, index uint64 }

// SeparateHardLinks gives root its own copy of each file that also has a name
// somewhere else, so that a write on one side can't reach the other. files are
// relative to root. The other names and what they hold stay as they are.
func SeparateHardLinks(root string, files []string) error {
	type found struct {
		names uint64
		id    fileID
	}
	at := make([]found, len(files))
	var next atomic.Int64
	var failed atomic.Pointer[error]
	var workers sync.WaitGroup
	for range min(8, runtime.GOMAXPROCS(0), len(files)/256+1) {
		workers.Go(func() {
			for failed.Load() == nil {
				i := int(next.Add(1) - 1)
				if i >= len(files) {
					return
				}
				names, id, err := hardLinks(filepath.Join(root, files[i]))
				if err != nil && !errors.Is(err, fs.ErrNotExist) {
					failed.CompareAndSwap(nil, &err)
				}
				at[i] = found{names, id}
			}
		})
	}
	workers.Wait()
	if err := failed.Load(); err != nil {
		return *err
	}
	inside := map[fileID]uint64{}
	for _, f := range at {
		if f.names > 1 {
			inside[f.id]++
		}
	}
	for i, f := range at {
		if f.names > inside[f.id] && f.names > 1 {
			if err := ownCopy(filepath.Join(root, files[i])); err != nil {
				return err
			}
		}
	}
	return nil
}

// ownCopy puts a copy of the file in its place, under a new identity.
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
