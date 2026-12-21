package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
	"github.com/LynnfiniteOrg/doppel/internal/lock"
)

const templateManifestName = "template.manifest.json"

type templateManifest struct {
	Dirs  []string         `json:"dirs"`
	Files map[string]int64 `json:"files"`
}

func initdbBaseArgs() []string {
	return []string{"-U", User, "-A", "trust", "-E", "UTF8", "--locale=C", "--no-sync", "--wal-segsize=1"}
}

func (s State) initFromTemplate(ctx context.Context, bin, dir string, log io.Writer) error {
	if _, err := os.Lstat(dir); err == nil {
		return &os.PathError{Op: "init", Path: dir, Err: os.ErrExist}
	}
	cacheRoot, ok := templateCacheRoot()
	if !ok {
		return s.initDBStaged(ctx, bin, dir, log)
	}
	key, err := s.templateKey(bin)
	if err != nil {
		return s.initDBStaged(ctx, bin, dir, log)
	}
	tmplRoot := filepath.Join(cacheRoot, "tmpl-"+key)
	tmplState := filepath.Join(tmplRoot, "state")
	manifestPath := filepath.Join(tmplRoot, templateManifestName)

	if verifyTemplate(tmplState, manifestPath) {
		if err := cloneTemplateStaged(tmplState, manifestPath, dir); err == nil {
			return nil
		} else if errors.Is(err, os.ErrExist) {
			return err
		}
	}

	lk, err := acquireTemplateLock(ctx, filepath.Join(cacheRoot, "tmpl-"+key+".lock"))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return s.initDBStaged(ctx, bin, dir, log)
	}
	if verifyTemplate(tmplState, manifestPath) {
		lk.Unlock()
		if err := cloneTemplateStaged(tmplState, manifestPath, dir); err == nil {
			return nil
		} else if errors.Is(err, os.ErrExist) {
			return err
		}
		return s.initDBStaged(ctx, bin, dir, log)
	}
	_ = os.RemoveAll(tmplRoot)

	buildParent, err := os.MkdirTemp(cacheRoot, "build-*")
	if err != nil {
		lk.Unlock()
		return s.initDBStaged(ctx, bin, dir, log)
	}
	buildState := filepath.Join(buildParent, "state")
	if err := s.initDBDirect(ctx, bin, buildState, log); err != nil {
		_ = os.RemoveAll(buildParent)
		lk.Unlock()
		return err
	}
	if err := writeTemplateManifest(buildState, filepath.Join(buildParent, templateManifestName)); err != nil {
		_ = os.RemoveAll(buildParent)
		lk.Unlock()
		return s.initDBStaged(ctx, bin, dir, log)
	}
	pubErr := renameNoReplace(buildParent, tmplRoot)
	if pubErr != nil {
		_ = os.RemoveAll(buildParent)
		lk.Unlock()
		return s.initDBStaged(ctx, bin, dir, log)
	}
	lk.Unlock()
	if err := cloneTemplateStaged(tmplState, manifestPath, dir); err != nil {
		if errors.Is(err, os.ErrExist) {
			return err
		}
		return s.initDBStaged(ctx, bin, dir, log)
	}
	return nil
}

func (s State) initDBStaged(ctx context.Context, bin, dir string, log io.Writer) error {
	if _, err := os.Lstat(dir); err == nil {
		return &os.PathError{Op: "init", Path: dir, Err: os.ErrExist}
	}
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	stageParent, err := os.MkdirTemp(parent, ".pg-init-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageParent)
	staged := filepath.Join(stageParent, "state")
	if err := s.initDBDirect(ctx, bin, staged, log); err != nil {
		return err
	}
	return renameNoReplace(staged, dir)
}

func cloneTemplateStaged(src, manifestPath, dst string) error {
	if _, err := os.Lstat(dst); err == nil {
		return &os.PathError{Op: "init", Path: dst, Err: os.ErrExist}
	}
	parent := filepath.Dir(dst)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	stageParent, err := os.MkdirTemp(parent, ".pg-init-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageParent)
	staged := filepath.Join(stageParent, "state")
	if _, err := clone.DirWithOptions(src, staged, clone.Options{PerDirectory: true}); err != nil {
		return err
	}
	if !verifyTemplate(staged, manifestPath) {
		return errors.New("staged template clone failed manifest verification")
	}
	return renameNoReplace(staged, dst)
}

func writeTemplateManifest(stateDir, manifestPath string) error {
	var dirs []string
	files := map[string]int64{}
	err := filepath.WalkDir(stateDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(stateDir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." {
				dirs = append(dirs, rel)
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("unexpected non-regular file in template: %s", path)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files[rel] = info.Size()
		return nil
	})
	if err != nil {
		return err
	}
	if len(files) == 0 || len(dirs) == 0 {
		return errors.New("empty template")
	}
	sort.Strings(dirs)
	b, err := json.Marshal(templateManifest{Dirs: dirs, Files: files})
	if err != nil {
		return err
	}
	return os.WriteFile(manifestPath, b, 0o600)
}

func verifyTemplate(stateDir, manifestPath string) bool {
	b, err := os.ReadFile(manifestPath)
	if err != nil {
		return false
	}
	var m templateManifest
	if err := json.Unmarshal(b, &m); err != nil || len(m.Files) == 0 || len(m.Dirs) == 0 {
		return false
	}
	wantDirs := make(map[string]struct{}, len(m.Dirs))
	for _, d := range m.Dirs {
		wantDirs[d] = struct{}{}
	}
	r, err := os.OpenRoot(stateDir)
	if err != nil {
		return false
	}
	defer r.Close()
	fileCount := 0
	dirCount := 0
	err = fs.WalkDir(r.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name == "." {
				return nil
			}
			if _, ok := wantDirs[name]; !ok {
				return fs.ErrInvalid
			}
			dirCount++
			return nil
		}
		if !d.Type().IsRegular() {
			return fs.ErrInvalid
		}
		wantSize, ok := m.Files[name]
		if !ok {
			return fs.ErrInvalid
		}
		info, err := d.Info()
		if err != nil || info.Size() != wantSize {
			return fs.ErrInvalid
		}
		fileCount++
		return nil
	})
	return err == nil && fileCount == len(m.Files) && dirCount == len(wantDirs)
}

func (s State) templateKey(bin string) (string, error) {
	pgInfo, err := os.Stat(filepath.Join(bin, exe("postgres")))
	if err != nil {
		return "", err
	}
	initInfo, err := os.Stat(filepath.Join(bin, exe("initdb")))
	if err != nil {
		return "", err
	}
	env := s.Env
	if env == nil {
		env = os.Environ()
	}
	env = ensureMacOSLocale(runtime.GOOS, env)
	lookup := func(key string) string {
		prefix := key + "="
		val := ""
		for _, kv := range env {
			if strings.HasPrefix(kv, prefix) {
				val = kv[len(prefix):]
			}
		}
		return val
	}
	h := sha256.New()
	writePart := func(v string) {
		h.Write([]byte(v))
		h.Write([]byte{0})
	}
	writePart("v3")
	writePart(bin)
	writePart(strconv.FormatInt(pgInfo.Size(), 10))
	writePart(strconv.FormatInt(pgInfo.ModTime().UnixNano(), 10))
	writePart(strconv.FormatInt(initInfo.Size(), 10))
	writePart(strconv.FormatInt(initInfo.ModTime().UnixNano(), 10))
	for _, arg := range initdbBaseArgs() {
		writePart(arg)
	}
	writePart(s.Database)
	writePart("TZ=" + lookup("TZ"))
	writePart("PGTZ=" + lookup("PGTZ"))
	writePart("LC_ALL=" + lookup("LC_ALL"))
	writePart("LANG=" + lookup("LANG"))
	writePart("LOCALTIME=" + systemTimezoneIdentity())
	return hex.EncodeToString(h.Sum(nil))[:24], nil
}

func acquireTemplateLock(ctx context.Context, path string) (*lock.Lock, error) {
	for {
		lk, err := lock.Try(path, true)
		if err == nil {
			return lk, nil
		}
		if !errors.Is(err, lock.ErrBusy) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
}
