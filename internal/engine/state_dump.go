package engine

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"unicode/utf8"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/state"
)

const stateDumpName = "state.dump.json.gz"

const stateDumpVersion = 3

const maxStateDumpBytes = 4 << 20

var (
	errStateDumpTooLarge    = errors.New("state dump exceeds cache size limit")
	errStateDumpEnvBypassed = errors.New("state dump cache bypassed by connection service env")

	onStateDumpCacheHit func(dir string)
)

type stateDump struct {
	Version int                       `json:"version"`
	State   config.State              `json:"state"`
	DumpEnv map[string]string         `json:"dump_env,omitempty"`
	Files   map[string]stateFileEntry `json:"files"`
	Tables  []state.Table             `json:"tables"`
}

func stateDumpEnvBypassed(st config.State) bool {
	if st.Type != "postgres" {
		return false
	}
	return os.Getenv("PGSERVICE") != "" || os.Getenv("PGSERVICEFILE") != ""
}

func currentStateDumpEnv(st config.State) map[string]string {
	if st.Type != "postgres" {
		return nil
	}
	env := make(map[string]string, 10)
	for _, key := range []string{
		"TZ", "PGTZ", "PGDATESTYLE", "PGOPTIONS", "PGCLIENTENCODING",
		"LC_ALL", "LANG", "LC_TIME", "LC_NUMERIC", "LC_MONETARY",
	} {
		if v, ok := os.LookupEnv(key); ok {
			env[key] = v
		}
	}
	if len(env) == 0 {
		return nil
	}
	return env
}

type stateFileEntry struct {
	Size    int64 `json:"size"`
	ModTime int64 `json:"mtime_ns"`
}

type limitWriter struct {
	w   io.Writer
	n   int64
	max int64
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.n+int64(len(p)) > l.max {
		return 0, errStateDumpTooLarge
	}
	n, err := l.w.Write(p)
	l.n += int64(n)
	return n, err
}

func checkTablesCacheable(tables []state.Table, maxBytes int64) error {
	var est int64 = 128
	add := func(n int64) bool {
		est += n
		return est <= maxBytes
	}
	for _, t := range tables {
		if !utf8.ValidString(t.Name) {
			return errors.New("state dump contains invalid UTF-8")
		}
		if !add(int64(len(t.Name)) + 48) {
			return errStateDumpTooLarge
		}
		for _, k := range t.Key {
			if !utf8.ValidString(k) {
				return errors.New("state dump contains invalid UTF-8")
			}
			if !add(int64(len(k)) + 4) {
				return errStateDumpTooLarge
			}
		}
		for _, c := range t.Columns {
			if !utf8.ValidString(c) {
				return errors.New("state dump contains invalid UTF-8")
			}
			if !add(int64(len(c)) + 4) {
				return errStateDumpTooLarge
			}
		}
		for _, row := range t.Rows {
			if !add(4) {
				return errStateDumpTooLarge
			}
			for k, v := range row {
				if !utf8.ValidString(k) {
					return errors.New("state dump contains invalid UTF-8")
				}
				if !add(int64(len(k)) + 5) {
					return errStateDumpTooLarge
				}
				if err := checkValueCacheable(v, &est, maxBytes); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func checkValueCacheable(v any, est *int64, maxBytes int64) error {
	switch v := v.(type) {
	case nil:
		*est += 5
	case bool:
		*est += 6
	case string:
		if !utf8.ValidString(v) {
			return errors.New("state dump contains invalid UTF-8")
		}
		*est += int64(len(v)) + 4
	case json.Number:
		if !utf8.ValidString(string(v)) {
			return errors.New("state dump contains invalid UTF-8")
		}
		*est += int64(len(v)) + 2
	case []any:
		*est += 4
		if *est > maxBytes {
			return errStateDumpTooLarge
		}
		for _, elem := range v {
			if err := checkValueCacheable(elem, est, maxBytes); err != nil {
				return err
			}
		}
	case map[string]any:
		*est += 4
		if *est > maxBytes {
			return errStateDumpTooLarge
		}
		for k, elem := range v {
			if !utf8.ValidString(k) {
				return errors.New("state dump contains invalid UTF-8")
			}
			*est += int64(len(k)) + 5
			if *est > maxBytes {
				return errStateDumpTooLarge
			}
			if err := checkValueCacheable(elem, est, maxBytes); err != nil {
				return err
			}
		}
	default:
		*est += 16
	}
	if *est > maxBytes {
		return errStateDumpTooLarge
	}
	return nil
}

func writeStateDump(dir string, st config.State, tables []state.Table) error {
	if stateDumpEnvBypassed(st) {
		return errStateDumpEnvBypassed
	}
	if err := checkTablesCacheable(tables, maxStateDumpBytes); err != nil {
		return err
	}
	entries, err := scanStateMetadata(filepath.Join(dir, "state"))
	if err != nil {
		return err
	}
	return writeDumpFile(dir, stateDumpName, stateDump{
		Version: stateDumpVersion,
		State:   st,
		DumpEnv: currentStateDumpEnv(st),
		Files:   entries,
		Tables:  tables,
	})
}

func writeDumpFile(dir, name string, value any) error {
	return publishDumpFile(dir, name, value, false)
}

func publishDumpFile(dir, name string, value any, onlyIfMissing bool) error {
	tmp, err := os.CreateTemp(dir, ".state.dump-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			os.Remove(tmpName)
		}
	}()
	gz, err := gzip.NewWriterLevel(tmp, gzip.BestSpeed)
	if err != nil {
		tmp.Close()
		return err
	}
	lw := &limitWriter{w: gz, max: maxStateDumpBytes}
	encErr := json.NewEncoder(lw).Encode(value)
	gzErr := gz.Close()
	closeErr := tmp.Close()
	if err := firstError(encErr, gzErr, closeErr); err != nil {
		return err
	}
	if onlyIfMissing {
		return os.Link(tmpName, filepath.Join(dir, name))
	}
	if err := os.Rename(tmpName, filepath.Join(dir, name)); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func readStateDump(dir string, st config.State) ([]state.Table, bool) {
	if stateDumpEnvBypassed(st) {
		return nil, false
	}
	var d stateDump
	if !readDumpFile(dir, stateDumpName, &d) || d.Version != stateDumpVersion || d.Files == nil {
		return nil, false
	}
	if !reflect.DeepEqual(d.State, st) || !reflect.DeepEqual(d.DumpEnv, currentStateDumpEnv(st)) {
		return nil, false
	}
	if !stateFilesMatchMeta(filepath.Join(dir, "state"), d.Files) {
		return nil, false
	}
	if onStateDumpCacheHit != nil {
		onStateDumpCacheHit(dir)
	}
	return d.Tables, true
}

func readDumpFile(dir, name string, value any) bool {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer r.Close()
	linfo, err := r.Lstat(name)
	if err != nil || !linfo.Mode().IsRegular() {
		return false
	}
	f, err := r.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	finfo, err := f.Stat()
	if err != nil || !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		return false
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		return false
	}
	defer gz.Close()
	lr := &io.LimitedReader{R: gz, N: maxStateDumpBytes + 1}
	dec := json.NewDecoder(lr)
	dec.UseNumber()
	if err := dec.Decode(value); err != nil {
		return false
	}
	var extra any
	if !errors.Is(dec.Decode(&extra), io.EOF) {
		return false
	}
	if _, err := io.Copy(io.Discard, lr); err != nil || lr.N == 0 {
		return false
	}
	if err := gz.Close(); err != nil {
		return false
	}
	return true
}

func openStateRoot(root string) (*os.Root, error) {
	info, err := os.Lstat(root)
	if err != nil {
		return nil, err
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return nil, fmt.Errorf("state directory %s must be a real directory", root)
	}
	return os.OpenRoot(root)
}

func scanStateMetadata(root string) (map[string]stateFileEntry, error) {
	r, err := openStateRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	entries := map[string]stateFileEntry{}
	err = fs.WalkDir(r.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("unsupported file type in state: %s", name)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		entries[name] = stateFileEntry{Size: info.Size(), ModTime: info.ModTime().UnixNano()}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

func stateFilesMatchMeta(root string, recorded map[string]stateFileEntry) bool {
	r, err := openStateRoot(root)
	if err != nil {
		return false
	}
	defer r.Close()
	n := 0
	err = fs.WalkDir(r.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fs.ErrInvalid
		}
		e, ok := recorded[name]
		if !ok {
			return fs.ErrInvalid
		}
		n++
		info, err := d.Info()
		if err != nil || info.Size() != e.Size || info.ModTime().UnixNano() != e.ModTime {
			return fs.ErrInvalid
		}
		return nil
	})
	return err == nil && n == len(recorded)
}

func removeStateDump(dir string) error {
	err := os.Remove(filepath.Join(dir, stateDumpName))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
