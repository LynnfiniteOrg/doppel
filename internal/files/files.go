package files

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"unicode/utf8"
)

const Dir = "files"

const TextLimit = 64 << 10

const NoiseLimit = 1 << 20

const (
	parallelScanMinFiles = 128
	filesPerScanWorker   = 64
	maxScanWorkers       = 8
	maxPooledBufCap      = 256 << 10
)

var ErrNotText = errors.New("not a text file within the limit")

type File struct {
	Size    int64
	SHA256  string
	Symlink string

	Text bool

	Blob        string
	ContentType string
	ETag        string
	Checksum    string
	Metadata    map[string]string
}

func (f File) Same(g File) bool {
	return f.SHA256 == g.SHA256 && f.Size == g.Size && (f.Symlink != "") == (g.Symlink != "") &&
		f.ContentType == g.ContentType && f.ETag == g.ETag && f.Checksum == g.Checksum && maps.Equal(f.Metadata, g.Metadata)
}

type Tree struct {
	Root  string
	Files map[string]File
}

func Scan(root string) (*Tree, error) {
	t, _, err := scan(root, false)
	return t, err
}

type scanResult struct {
	file  File
	mtime int64
	err   error
}

type fileHasher struct {
	buf     bytes.Buffer
	lr      io.LimitedReader
	h       hash.Hash
	copyBuf []byte
	sumBuf  [sha256.Size]byte
	hexBuf  [sha256.Size * 2]byte
}

var fileHasherPool = sync.Pool{
	New: func() any {
		return &fileHasher{}
	},
}

func acquireFileHasher() *fileHasher {
	return fileHasherPool.Get().(*fileHasher)
}

func releaseFileHasher(fh *fileHasher) {
	if fh.buf.Cap() > maxPooledBufCap {
		fh.buf = bytes.Buffer{}
	} else {
		fh.buf.Reset()
	}
	fileHasherPool.Put(fh)
}

func scan(root string, needTimes bool) (*Tree, map[string]int64, error) {
	t := &Tree{Root: root, Files: map[string]File{}}
	var times map[string]int64
	if needTimes {
		times = map[string]int64{}
	}
	r, err := open(root)
	if r == nil || err != nil {
		return t, times, err
	}
	defer r.Close()
	fsys := r.FS()
	var regulars []string
	var links []struct {
		name   string
		target string
	}
	err = fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, err := fs.ReadLink(fsys, name)
			if err != nil {
				return err
			}
			links = append(links, struct {
				name   string
				target string
			}{name: name, target: target})
		case d.Type().IsRegular():
			regulars = append(regulars, name)
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("read files in %s: %w", root, err)
	}
	if total := len(links) + len(regulars); total > 0 {
		t.Files = make(map[string]File, total)
	}
	for _, l := range links {
		t.Files[l.name] = linkFile(l.target)
	}
	if len(regulars) == 0 {
		return t, times, nil
	}
	if needTimes {
		times = make(map[string]int64, len(regulars))
	}
	workers := min(runtime.GOMAXPROCS(0), maxScanWorkers, len(regulars)/filesPerScanWorker)
	if len(regulars) < parallelScanMinFiles || workers <= 1 {
		hasher := acquireFileHasher()
		defer releaseFileHasher(hasher)
		for _, name := range regulars {
			f, mtime, err := hasher.hash(r, name, needTimes)
			if err != nil {
				return nil, nil, fmt.Errorf("read files in %s: %w", root, err)
			}
			t.Files[name] = f
			if needTimes {
				times[name] = mtime
			}
		}
		return t, times, nil
	}

	results := make([]scanResult, len(regulars))
	var next atomic.Int64
	var failed atomic.Bool
	runWorker := func() {
		hasher := acquireFileHasher()
		defer releaseFileHasher(hasher)
		for !failed.Load() {
			i := int(next.Add(1) - 1)
			if i >= len(regulars) {
				return
			}
			f, mtime, err := hasher.hash(r, regulars[i], needTimes)
			results[i] = scanResult{file: f, mtime: mtime, err: err}
			if err != nil {
				failed.Store(true)
				return
			}
		}
	}
	var wg sync.WaitGroup
	for range workers - 1 {
		wg.Go(runWorker)
	}
	runWorker()
	wg.Wait()
	for i, name := range regulars {
		if results[i].err != nil {
			return nil, nil, fmt.Errorf("read files in %s: %w", root, results[i].err)
		}
		t.Files[name] = results[i].file
		if needTimes {
			times[name] = results[i].mtime
		}
	}
	return t, times, nil
}

func linkFile(target string) File {
	sum := sha256.Sum256([]byte(target))
	return File{Size: int64(len(target)), SHA256: hex.EncodeToString(sum[:]), Symlink: target}
}

func open(root string) (*os.Root, error) {
	if err := isDir(root); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return os.OpenRoot(root)
}

func isDir(root string) error {
	info, err := os.Lstat(root)
	switch {
	case err != nil:
		return err
	case info.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("files: %s is a symbolic link; the files directory must be a directory", root)
	case !info.IsDir():
		return fmt.Errorf("files: %s is not a directory", root)
	}
	return nil
}

func (fh *fileHasher) hash(r *os.Root, name string, needTimes bool) (File, int64, error) {
	f, err := r.Open(filepath.FromSlash(name))
	if err != nil {
		return File{}, 0, err
	}
	defer f.Close()
	var mtime int64
	if needTimes {
		info, err := f.Stat()
		if err != nil {
			return File{}, 0, err
		}
		mtime = info.ModTime().UnixNano()
	}
	fh.buf.Reset()
	fh.lr.R = f
	fh.lr.N = NoiseLimit + 1
	_, err = fh.buf.ReadFrom(&fh.lr)
	fh.lr.R = nil
	if err != nil {
		return File{}, 0, err
	}
	b := fh.buf.Bytes()
	if len(b) <= NoiseLimit {
		sum := sha256.Sum256(b)
		hex.Encode(fh.hexBuf[:], sum[:])
		return File{Size: int64(len(b)), SHA256: string(fh.hexBuf[:]), Text: IsText(b)}, mtime, nil
	}
	if fh.h == nil {
		fh.h = sha256.New()
		fh.copyBuf = make([]byte, 32<<10)
	} else {
		fh.h.Reset()
	}
	fh.h.Write(b)
	n, err := io.CopyBuffer(fh.h, f, fh.copyBuf)
	if err != nil {
		return File{}, 0, err
	}
	sum := fh.h.Sum(fh.sumBuf[:0])
	hex.Encode(fh.hexBuf[:], sum)
	size := int64(len(b)) + n
	return File{Size: size, SHA256: string(fh.hexBuf[:])}, mtime, nil
}

func (t *Tree) ReadText(name string, limit int64) (string, error) {
	if t == nil {
		return "", fs.ErrNotExist
	}
	f, ok := t.Files[name]
	if !ok {
		return "", fs.ErrNotExist
	}
	if !f.Text || f.Size > limit {
		return "", ErrNotText
	}
	in, err := t.open(name, f)
	if err != nil {
		return "", err
	}
	defer in.Close()
	b, err := io.ReadAll(io.LimitReader(in, f.Size+1))
	if err != nil {
		return "", err
	}
	if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != f.SHA256 {
		return "", fmt.Errorf("files: %s changed after it was read", name)
	}
	return string(b), nil
}

func (t *Tree) open(name string, f File) (*os.File, error) {
	if f.Blob != "" {
		return os.Open(f.Blob)
	}
	r, err := os.OpenRoot(t.Root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return r.Open(filepath.FromSlash(name))
}

func IsText(b []byte) bool {
	return bytes.IndexByte(b, 0) < 0 && utf8.Valid(b)
}

func Prepare(root string, dirs []string) error {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	if err := isDir(root); err != nil || len(dirs) == 0 {
		return err
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, d := range dirs {
		if err := r.MkdirAll(filepath.FromSlash(d), 0o755); err != nil {
			return fmt.Errorf("files.dirs %q: %w", d, err)
		}
	}
	return nil
}
