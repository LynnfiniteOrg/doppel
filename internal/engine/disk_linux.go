package engine

import (
	"bytes"
	"encoding/binary"
	"path/filepath"
	"slices"
	"sync"

	"golang.org/x/sys/unix"
)

const (
	dirBufSize      = 8 << 10
	maxOpenDirDepth = 32
)

var dirBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, dirBufSize)
		return &b
	},
}

// dirBytesAndLinks also lists the symbolic links in root, relative to it.
func dirBytesAndLinks(root string) (int64, []string) {
	fd, err := openDirNoFollow(root)
	if err != nil {
		return 0, nil
	}
	links := []string{}
	total := walkFromFD(fd, root, &links)
	return total, links
}

func dirBytes(root string) int64 {
	fd, err := openDirNoFollow(root)
	if err == nil {
		return dirContentsFromFD(fd, root)
	}
	if err == unix.ENOTDIR {
		var stat unix.Stat_t
		if lstatRetry(root, &stat) == nil && stat.Mode&unix.S_IFMT == unix.S_IFREG {
			return stat.Size
		}
	}
	return 0
}

func dirContentsBytes(path string) int64 {
	fd, err := openDirNoFollow(path)
	if err != nil {
		return 0
	}
	return dirContentsFromFD(fd, path)
}

func dirContentsFromFD(fd int, root string) int64 { return walkFromFD(fd, root, nil) }

func walkFromFD(fd int, root string, links *[]string) int64 {
	bp := dirBufPool.Get().(*[]byte)
	defer dirBufPool.Put(bp)
	w := linuxDirWalker{root: root, buf: *bp, links: links}
	return w.walkFD(fd, 0)
}

type linuxDirWalker struct {
	root  string
	buf   []byte
	stack []string
	links *[]string
}

func (w *linuxDirWalker) link(name string) {
	if w.links != nil {
		*w.links = append(*w.links, filepath.Join(append(slices.Clone(w.stack), name)...))
	}
}

func (w *linuxDirWalker) currentPath() string {
	parts := make([]string, 0, len(w.stack)+1)
	parts = append(parts, w.root)
	parts = append(parts, w.stack...)
	return filepath.Join(parts...)
}

func (w *linuxDirWalker) walkFD(fd int, depth int) int64 {
	var total int64
	var dirs []string
	var stat unix.Stat_t
	for {
		n, err := getdentsRetry(fd, w.buf)
		if err != nil {
			unix.Close(fd)
			if len(w.stack) == 0 {
				return walkDirBytes(w.root)
			}
			return total
		}
		if n == 0 {
			break
		}
		for off := 0; off < n; {
			if off+19 > n {
				break
			}
			ino := binary.NativeEndian.Uint64(w.buf[off : off+8])
			reclen := int(binary.NativeEndian.Uint16(w.buf[off+16 : off+18]))
			if reclen <= 19 || off+reclen > n {
				break
			}
			typ := w.buf[off+18]
			nameBytes := w.buf[off+19 : off+reclen]
			off += reclen
			if ino == 0 {
				continue
			}
			if nul := bytes.IndexByte(nameBytes, 0); nul >= 0 {
				nameBytes = nameBytes[:nul]
			}
			if len(nameBytes) == 0 ||
				(len(nameBytes) == 1 && nameBytes[0] == '.') ||
				(len(nameBytes) == 2 && nameBytes[0] == '.' && nameBytes[1] == '.') {
				continue
			}
			switch typ {
			case unix.DT_REG:
				if fstatatRetry(fd, string(nameBytes), &stat) == nil && stat.Mode&unix.S_IFMT == unix.S_IFREG {
					total += stat.Size
				}
			case unix.DT_DIR:
				dirs = append(dirs, string(nameBytes))
			case unix.DT_LNK:
				w.link(string(nameBytes))
			case unix.DT_UNKNOWN:
				name := string(nameBytes)
				if fstatatRetry(fd, name, &stat) == nil {
					switch stat.Mode & unix.S_IFMT {
					case unix.S_IFREG:
						total += stat.Size
					case unix.S_IFDIR:
						dirs = append(dirs, name)
					case unix.S_IFLNK:
						w.link(name)
					}
				}
			}
		}
	}
	if len(dirs) == 0 {
		unix.Close(fd)
		return total
	}
	if depth >= maxOpenDirDepth {
		unix.Close(fd)
		for _, name := range dirs {
			w.stack = append(w.stack, name)
			if childFD, err := openDirNoFollow(w.currentPath()); err == nil {
				total += w.walkFD(childFD, depth+1)
			}
			w.stack = w.stack[:len(w.stack)-1]
		}
		return total
	}
	closed := false
	for i, name := range dirs {
		childFD, err := openatDirNoFollow(fd, name)
		if err == nil {
			w.stack = append(w.stack, name)
			total += w.walkFD(childFD, depth+1)
			w.stack = w.stack[:len(w.stack)-1]
			continue
		}
		if err == unix.EMFILE || err == unix.ENFILE {
			unix.Close(fd)
			closed = true
			for _, rem := range dirs[i:] {
				w.stack = append(w.stack, rem)
				if cfd, cerr := openDirNoFollow(w.currentPath()); cerr == nil {
					total += w.walkFD(cfd, maxOpenDirDepth)
				}
				w.stack = w.stack[:len(w.stack)-1]
			}
			break
		}
	}
	if !closed {
		unix.Close(fd)
	}
	return total
}

func openDirNoFollow(path string) (int, error) {
	for {
		fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		if err != unix.EINTR {
			return fd, err
		}
	}
}

func openatDirNoFollow(dirfd int, name string) (int, error) {
	for {
		fd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		if err != unix.EINTR {
			return fd, err
		}
	}
}

func getdentsRetry(fd int, buf []byte) (int, error) {
	for {
		n, err := unix.Getdents(fd, buf)
		if err != unix.EINTR {
			return n, err
		}
	}
}

func fstatatRetry(dirfd int, name string, stat *unix.Stat_t) error {
	for {
		err := unix.Fstatat(dirfd, name, stat, unix.AT_SYMLINK_NOFOLLOW)
		if err != unix.EINTR {
			return err
		}
	}
}

func lstatRetry(path string, stat *unix.Stat_t) error {
	for {
		err := unix.Lstat(path, stat)
		if err != unix.EINTR {
			return err
		}
	}
}
