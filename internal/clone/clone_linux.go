package clone

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/unix"
)

var errUnsupported = errors.New("clone: copy-on-write not supported")

type filesystems struct {
	src, dst         uint64
	srcType, dstType int64
}

var reflinks sync.Map

func filesystemsOf(src, dstDir string) (filesystems, bool) {
	var a, b unix.Stat_t
	var fa, fb unix.Statfs_t
	if unix.Stat(src, &a) != nil || unix.Stat(dstDir, &b) != nil || unix.Statfs(src, &fa) != nil || unix.Statfs(dstDir, &fb) != nil {
		return filesystems{}, false
	}
	return filesystems{src: a.Dev, dst: b.Dev, srcType: int64(fa.Type), dstType: int64(fb.Type)}, true
}

func CopyOnWrite(src, dstDir string) bool {
	if os.Getenv("DOPPEL_CLONE") == string(Copy) {
		return false
	}
	key, ok := filesystemsOf(src, dstDir)
	if !ok {
		return false
	}
	if known, ok := reflinks.Load(key); ok {
		return known.(bool)
	}
	supported := key.src == key.dst && probeReflink(dstDir)
	reflinks.Store(key, supported)
	return supported
}

func probeReflink(dir string) bool {
	in, err := os.CreateTemp(dir, ".reflink-probe-*")
	if err != nil {
		return false
	}
	defer os.Remove(in.Name())
	defer in.Close()
	if _, err := in.Write(make([]byte, 4096)); err != nil {
		return false
	}
	out, err := os.CreateTemp(dir, ".reflink-probe-*")
	if err != nil {
		return false
	}
	defer os.Remove(out.Name())
	defer out.Close()
	return unix.IoctlFileClone(int(out.Fd()), int(in.Fd())) == nil
}

func cowDir(src, dst string, opts Options) (Method, error) {
	key, known := filesystemsOf(src, filepath.Dir(dst))
	if known {
		if supported, ok := reflinks.Load(key); ok && !supported.(bool) {
			return "", errUnsupported
		}
	}
	err := walk(src, dst, opts, nil, reflinkFile)
	if err != nil {
		if err == errUnsupported && known {
			reflinks.Store(key, false)
		}
		return "", err
	}
	if known {
		reflinks.Store(key, true)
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
