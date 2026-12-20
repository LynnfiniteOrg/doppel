package engine

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/state"
)

const stateDumpName = "state.dump.json.gz"

const (
	stateDumpVersion   = 3
	batchedDumpVersion = 4
	batchedDumpFormat  = "doppel-state-batches"
	stateDumpBatchRows = 768
)

const maxStateDumpBytes = 4 << 20

var (
	errStateDumpTooLarge    = errors.New("state dump exceeds cache size limit")
	errStateDumpEnvBypassed = errors.New("state dump cache bypassed by connection service env")

	onStateDumpCacheHit func(dir string)
)

type stateDump = stateDumpData[state.Table]

type stateDumpData[T any] struct {
	Version int                       `json:"version"`
	State   config.State              `json:"state"`
	DumpEnv map[string]string         `json:"dump_env,omitempty"`
	Files   map[string]stateFileEntry `json:"files"`
	Tables  []T                       `json:"tables"`
}

type cachedTable struct {
	state.Table
	Rows     []any `json:"rows"`
	RowCount int   `json:"row_count,omitempty"`
}

type stateDumpBatch[T any] struct {
	Batch int `json:"batch"`
	Rows  []T `json:"rows"`
}

func unpackCachedTables(cached []cachedTable) ([]state.Table, bool) {
	if cached == nil {
		return nil, true
	}
	tables := make([]state.Table, len(cached))
	for i, t := range cached {
		tables[i] = t.Table
		if t.Rows == nil {
			continue
		}
		tables[i].Rows = make([]state.Row, len(t.Rows))
		for j, value := range t.Rows {
			row, ok := value.(map[string]any)
			if !ok && value != nil {
				return nil, false
			}
			tables[i].Rows[j] = row
		}
	}
	return tables, true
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
	d := stateDump{
		Version: stateDumpVersion,
		State:   st,
		DumpEnv: currentStateDumpEnv(st),
		Files:   entries,
		Tables:  tables,
	}
	if st.Type == "postgres" {
		n := 0
		for _, t := range tables {
			n += len(t.Rows)
		}
		if n > 2*stateDumpBatchRows {
			return publishDumpStream(dir, stateDumpName, batchedDumpFormat, false, func(enc *json.Encoder) error {
				return encodeStateBatches(enc, d)
			})
		}
	}
	return writeDumpFile(dir, stateDumpName, d)
}

func encodeStateBatches(enc *json.Encoder, d stateDump) error {
	header := stateDumpData[cachedTable]{
		Version: batchedDumpVersion,
		State:   d.State,
		DumpEnv: d.DumpEnv,
		Files:   d.Files,
		Tables:  make([]cachedTable, len(d.Tables)),
	}
	for i, t := range d.Tables {
		header.Tables[i] = cachedTable{Table: t, RowCount: len(t.Rows)}
		if t.Rows != nil {
			header.Tables[i].Rows = []any{}
		}
	}
	if err := enc.Encode(header); err != nil {
		return err
	}
	batch := 0
	for _, t := range d.Tables {
		for lo := 0; lo < len(t.Rows); lo += stateDumpBatchRows {
			batch++
			rows := t.Rows[lo:min(lo+stateDumpBatchRows, len(t.Rows))]
			if err := enc.Encode(stateDumpBatch[state.Row]{Batch: batch, Rows: rows}); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeDumpFile(dir, name string, value any) error {
	return publishDumpFile(dir, name, value, false)
}

func publishDumpFile(dir, name string, value any, onlyIfMissing bool) error {
	return publishDumpStream(dir, name, "", onlyIfMissing, func(enc *json.Encoder) error { return enc.Encode(value) })
}

func publishDumpStream(dir, name, format string, onlyIfMissing bool, write func(*json.Encoder) error) error {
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
	gz.Comment = format
	lw := &limitWriter{w: gz, max: maxStateDumpBytes}
	encErr := write(json.NewEncoder(lw))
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
	var d stateDumpData[cachedTable]
	ok := readDumpStream(dir, stateDumpName, func(r io.Reader, format string) bool {
		if format == batchedDumpFormat {
			return st.Type == "postgres" && readStateBatches(r, dir, st, &d)
		}
		return decodeDump(r, &d) && d.Version == stateDumpVersion &&
			validDumpHeader(d, st) && stateFilesMatchMeta(filepath.Join(dir, "state"), d.Files)
	})
	if !ok {
		return nil, false
	}
	tables, ok := unpackCachedTables(d.Tables)
	if !ok {
		return nil, false
	}
	if onStateDumpCacheHit != nil {
		onStateDumpCacheHit(dir)
	}
	return tables, true
}

func validDumpHeader(d stateDumpData[cachedTable], st config.State) bool {
	return d.Files != nil && reflect.DeepEqual(d.State, st) && reflect.DeepEqual(d.DumpEnv, currentStateDumpEnv(st))
}

func readStateBatches(r io.Reader, dir string, st config.State, d *stateDumpData[cachedTable]) bool {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 128<<10), maxStateDumpBytes+1)
	if !scanner.Scan() || !decodeDump(bytes.NewReader(scanner.Bytes()), d) || d.Version != batchedDumpVersion || !validDumpHeader(*d, st) {
		return false
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	var bad atomic.Bool
	wg.Go(func() {
		if !stateFilesMatchMeta(filepath.Join(dir, "state"), d.Files) {
			bad.Store(true)
		}
	})
	workers := min(4, (runtime.GOMAXPROCS(0)+2)/3)
	slots := make(chan struct{}, workers)
	remaining := maxStateDumpBytes / 3
	batch := 0
	for i := range d.Tables {
		t := &d.Tables[i]
		n := t.RowCount
		if len(t.Rows) != 0 || n < 0 || n > remaining || t.Rows == nil && n > 0 {
			return false
		}
		if n == 0 {
			continue
		}
		remaining -= n
		t.Rows = make([]any, n)
		for lo := 0; lo < n; lo += stateDumpBatchRows {
			if bad.Load() || !scanner.Scan() {
				return false
			}
			batch++
			hi := min(n, lo+stateDumpBatchRows)
			rows := t.Rows[lo:hi:hi]
			num, data := batch, bytes.Clone(scanner.Bytes())
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				chunk := stateDumpBatch[any]{Rows: rows[:0]}
				if !decodeDump(bytes.NewReader(data), &chunk) || chunk.Batch != num || len(chunk.Rows) != len(rows) {
					bad.Store(true)
					return
				}
				copy(rows, chunk.Rows)
			})
		}
	}
	if batch == 0 || scanner.Scan() || scanner.Err() != nil {
		return false
	}
	wg.Wait()
	return !bad.Load()
}

func decodeDump(r io.Reader, value any) bool {
	dec := json.NewDecoder(r)
	dec.UseNumber()
	if err := dec.Decode(value); err != nil {
		return false
	}
	return errors.Is(dec.Decode(new(any)), io.EOF)
}

func readDumpFile(dir, name string, value any) bool {
	return readDumpStream(dir, name, func(r io.Reader, format string) bool { return decodeDump(r, value) })
}

func readDumpStream(dir, name string, read func(io.Reader, string) bool) bool {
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
	if !read(lr, gz.Comment) {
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
