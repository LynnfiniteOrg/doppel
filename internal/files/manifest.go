package files

import (
	"encoding/json"
	"io/fs"
	"os"
)

const ManifestName = "files.manifest.json"

const manifestVersion = 1

type manifest struct {
	Version int                      `json:"version"`
	Files   map[string]manifestEntry `json:"files"`
}

type manifestEntry struct {
	Size    int64  `json:"size"`
	SHA256  string `json:"sha256"`
	Symlink string `json:"symlink,omitempty"`
	Text    bool   `json:"text,omitempty"`
	ModTime int64  `json:"mtime_ns,omitempty"`
}

func WriteManifest(root, path string) (*Tree, error) {
	t, times, err := scan(root)
	if err != nil {
		return nil, err
	}
	m := manifest{Version: manifestVersion, Files: make(map[string]manifestEntry, len(t.Files))}
	for name, f := range t.Files {
		m.Files[name] = manifestEntry{Size: f.Size, SHA256: f.SHA256, Symlink: f.Symlink, Text: f.Text, ModTime: times[name]}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return t, os.WriteFile(path, b, 0o644)
}

func ReadManifest(root, path string) (*Tree, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var m manifest
	if json.Unmarshal(b, &m) != nil || m.Version != manifestVersion || m.Files == nil {
		return nil, false
	}
	t := &Tree{Root: root, Files: make(map[string]File, len(m.Files))}
	for name, e := range m.Files {
		t.Files[name] = File{Size: e.Size, SHA256: e.SHA256, Symlink: e.Symlink, Text: e.Text}
	}
	if !matches(root, m.Files) {
		return nil, false
	}
	return t, true
}

func matches(root string, recorded map[string]manifestEntry) bool {
	r, err := open(root)
	if err != nil {
		return false
	}
	if r == nil {
		return len(recorded) == 0
	}
	defer r.Close()
	fsys := r.FS()
	n := 0
	err = fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		isLink := d.Type()&fs.ModeSymlink != 0
		if !isLink && !d.Type().IsRegular() {
			return nil
		}
		e, ok := recorded[name]
		if !ok || (e.Symlink != "") != isLink {
			return fs.ErrInvalid
		}
		n++
		if isLink {
			target, err := fs.ReadLink(fsys, name)
			if err != nil {
				return err
			}
			if target != e.Symlink {
				return fs.ErrInvalid
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() != e.Size || info.ModTime().UnixNano() != e.ModTime {
			return fs.ErrInvalid
		}
		return nil
	})
	return err == nil && n == len(recorded)
}
