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
		if perr := settleClone(dst, opts); perr != nil {
			_ = os.RemoveAll(dst)
			return "", perr
		}
		return Clonefile, nil
	case errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.EXDEV):
		return "", errUnsupported
	default:
		return "", err
	}
}

// settleClone goes over a whole-folder clone: it takes out what was to be
// skipped, and checks the links, which the clone holds exactly as they were.
func settleClone(dst string, opts Options) error {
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
			if !IsLink(d.Type()) {
				return nil
			}
			text, err := opts.linkText(rel)
			if err != nil {
				return err
			}
			if now, err := os.Readlink(path); err != nil || now == text {
				return err
			}
			return replaceLink(path, text)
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
