package files

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"unicode/utf8"
)

const Dir = "files"

const TextLimit = 64 << 10

const NoiseLimit = 1 << 20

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
	t, _, err := scan(root)
	return t, err
}

func scan(root string) (*Tree, map[string]int64, error) {
	t := &Tree{Root: root, Files: map[string]File{}}
	times := map[string]int64{}
	r, err := open(root)
	if r == nil || err != nil {
		return t, times, err
	}
	defer r.Close()
	fsys := r.FS()
	var buf bytes.Buffer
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
			t.Files[name] = linkFile(target)
		case d.Type().IsRegular():
			f, err := hashFile(fsys, name, &buf)
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			t.Files[name] = f
			times[name] = info.ModTime().UnixNano()
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("read files in %s: %w", root, err)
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

func hashFile(fsys fs.FS, name string, buf *bytes.Buffer) (File, error) {
	f, err := fsys.Open(name)
	if err != nil {
		return File{}, err
	}
	defer f.Close()
	buf.Reset()
	if _, err := buf.ReadFrom(io.LimitReader(f, NoiseLimit+1)); err != nil {
		return File{}, err
	}
	if buf.Len() <= NoiseLimit {
		sum := sha256.Sum256(buf.Bytes())
		return File{Size: int64(buf.Len()), SHA256: hex.EncodeToString(sum[:]), Text: IsText(buf.Bytes())}, nil
	}
	h := sha256.New()
	h.Write(buf.Bytes())
	n, err := io.Copy(h, f)
	if err != nil {
		return File{}, err
	}
	size := int64(buf.Len()) + n
	return File{Size: size, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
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
	return utf8.Valid(b) && bytes.IndexByte(b, 0) < 0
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
