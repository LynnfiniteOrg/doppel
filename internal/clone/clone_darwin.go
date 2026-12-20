package clone

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

var errUnsupported = errors.New("clone: copy-on-write not supported")

func cowDir(src, dst string, opts Options) (Method, error) {
	err := unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW)
	switch {
	case err == nil:
		if opts.Skip != nil || opts.regularBytes != nil {
			if perr := pruneSkipped(dst, opts); perr != nil {
				_ = os.RemoveAll(dst)
				return "", perr
			}
		}
		return Clonefile, nil
	case errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.EXDEV):
		return "", errUnsupported
	default:
		return "", err
	}
}

func pruneSkipped(dst string, opts Options) error {
	return filepath.WalkDir(dst, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dst, path)
		if err != nil {
			return err
		}
		if !shouldSkip(opts, rel, d) {
			if opts.regularBytes != nil && d.Type().IsRegular() {
				info, err := d.Info()
				if err != nil {
					return err
				}
				*opts.regularBytes += info.Size()
			}
			return nil
		}
		if d.IsDir() {
			if err := os.RemoveAll(path); err != nil {
				return err
			}
			return filepath.SkipDir
		}
		return os.Remove(path)
	})
}
