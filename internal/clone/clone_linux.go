package clone

import (
	"errors"
	"io/fs"
	"os"

	"golang.org/x/sys/unix"
)

var errUnsupported = errors.New("clone: copy-on-write not supported")

func cowDir(src, dst string, opts Options) (Method, error) {
	err := walk(src, dst, opts, nil, reflinkFile)
	if err != nil {
		return "", err
	}
	return Reflink, nil
}

func reflinkFile(src, dst string, info fs.FileInfo) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}
	err = unix.IoctlFileClone(int(out.Fd()), int(in.Fd()))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EXDEV) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOTTY) {
		return errUnsupported
	}
	return err
}
