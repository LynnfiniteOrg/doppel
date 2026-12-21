package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/LynnfiniteOrg/doppel/internal/envvars"
	"github.com/LynnfiniteOrg/doppel/internal/state"
	_ "modernc.org/sqlite"
)

type State struct {
	Databases []string
}

func (s State) Init(ctx context.Context, dir string, log io.Writer) error {
	return os.MkdirAll(dir, 0o755)
}

func (s State) Start(ctx context.Context, dir string, log io.Writer) (state.Running, error) {
	return &running{dir: dir, databases: s.Databases}, nil
}

type sqlitePredSnapshot struct {
	info    os.FileInfo
	header  [100]byte
	path    string
	refs    int
	retired bool
}

type running struct {
	dir            string
	databases      []string
	predMu         sync.Mutex
	predDir        string
	predSeq        uint64
	predActiveRefs int
	predStopped    bool
	predCache      map[string]*sqlitePredSnapshot
}

func (r *running) Env() map[string]string {
	return map[string]string{
		envvars.StateDir:   r.dir,
		envvars.SQLitePath: filepath.Join(r.dir, r.databases[0]),
	}
}

func (r *running) Stop() error {
	r.clearPredCache()
	return nil
}

func (r *running) Dump(ctx context.Context) ([]state.Table, error) {
	return dumpDir(ctx, r.dir, r.databases, false)
}

func (r *running) CheckPredicate(ctx context.Context, query, dbName string) (bool, error) {
	if err := state.ValidatePredicateSQLFor(query, state.DialectSQLite); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	target := ""
	if dbName == "" {
		if len(r.databases) > 0 {
			target = r.databases[0]
		}
	} else {
		for _, cand := range r.databases {
			if cand == dbName || strings.TrimSuffix(cand, filepath.Ext(cand)) == dbName {
				target = cand
				break
			}
		}
	}
	if target == "" {
		return false, fmt.Errorf("%w: unknown database %q", state.ErrInvalidPredicate, dbName)
	}
	path := filepath.Join(r.dir, target)
	hdr, before, exists, err := readSQLiteHeader(path)
	if err != nil {
		return false, err
	}
	if !exists {
		return false, nil
	}
	if hdr[18] == 2 && hdr[19] == 2 {
		return queryPredicateSQLite(ctx, sqlitePredicateDSN(path), query)
	}
	activeJournal, err := hasActiveJournal(path + "-journal")
	if err != nil {
		return false, err
	}
	if activeJournal {
		return false, nil
	}
	locked, err := hasSQLiteExclusiveLock(path)
	if err != nil {
		return false, err
	}
	if locked {
		return false, nil
	}
	snap := r.acquirePredSnapshot(target, before, hdr)
	if snap == nil {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		tmpPath, err := r.allocPredSnapshotPath()
		if err != nil {
			return false, err
		}
		if err := copyRegularFileContext(ctx, path, tmpPath); err != nil {
			_ = os.Remove(tmpPath)
			r.releasePredDirRef()
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			if errors.Is(err, errSourceMissing) || errors.Is(err, errSkipSpecial) {
				return false, nil
			}
			return false, err
		}
		unchanged, err := sqliteFileUnchanged(path, before, hdr)
		if err != nil {
			_ = os.Remove(tmpPath)
			r.releasePredDirRef()
			return false, err
		}
		if !unchanged {
			_ = os.Remove(tmpPath)
			r.releasePredDirRef()
			return false, nil
		}
		snap = r.storePredSnapshot(target, tmpPath, before, hdr)
	}
	defer r.releasePredSnapshot(snap)

	matched, transient, err := queryPredicateSQLiteTransient(ctx, sqlitePredicateImmutableDSN(snap.path), query)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if transient {
			r.invalidatePredSnapshot(target, snap)
			unchanged, uerr := sqliteFileUnchanged(path, before, hdr)
			if uerr == nil && !unchanged {
				return false, nil
			}
		}
		return false, err
	}
	return matched, nil
}

func (r *running) acquirePredSnapshot(dbKey string, info os.FileInfo, header [100]byte) *sqlitePredSnapshot {
	r.predMu.Lock()
	defer r.predMu.Unlock()
	if r.predStopped {
		return nil
	}
	snap := r.predCache[dbKey]
	if snap != nil && !snap.retired &&
		os.SameFile(snap.info, info) &&
		snap.info.Size() == info.Size() &&
		snap.info.ModTime().Equal(info.ModTime()) &&
		snap.header == header {
		snap.refs++
		r.predActiveRefs++
		return snap
	}
	return nil
}

func (r *running) allocPredSnapshotPath() (string, error) {
	r.predMu.Lock()
	defer r.predMu.Unlock()
	if r.predStopped {
		return "", context.Canceled
	}
	if r.predDir == "" {
		dir, err := os.MkdirTemp("", "doppel-sqlite-pred-*")
		if err != nil {
			return "", err
		}
		r.predDir = dir
	}
	r.predSeq++
	r.predActiveRefs++
	return filepath.Join(r.predDir, fmt.Sprintf("snap-%d.db", r.predSeq)), nil
}

func (r *running) releasePredDirRef() {
	r.predMu.Lock()
	r.predActiveRefs--
	var removeDir string
	if r.predStopped && r.predDir != "" && r.predActiveRefs == 0 {
		removeDir = r.predDir
		r.predDir = ""
	}
	r.predMu.Unlock()
	if removeDir != "" {
		_ = os.RemoveAll(removeDir)
	}
}

func (r *running) storePredSnapshot(dbKey, tmpPath string, info os.FileInfo, header [100]byte) *sqlitePredSnapshot {
	r.predMu.Lock()
	snap := &sqlitePredSnapshot{
		info:   info,
		header: header,
		path:   tmpPath,
		refs:   1,
	}
	if r.predStopped {
		snap.retired = true
		r.predMu.Unlock()
		return snap
	}
	if r.predCache == nil {
		r.predCache = map[string]*sqlitePredSnapshot{}
	}
	var removeOld string
	if old := r.predCache[dbKey]; old != nil {
		old.retired = true
		if old.refs == 0 {
			removeOld = old.path
		}
	}
	r.predCache[dbKey] = snap
	r.predMu.Unlock()
	if removeOld != "" {
		_ = os.Remove(removeOld)
	}
	return snap
}

func (r *running) releasePredSnapshot(snap *sqlitePredSnapshot) {
	if snap == nil {
		return
	}
	r.predMu.Lock()
	snap.refs--
	r.predActiveRefs--
	var removeFile, removeDir string
	if snap.refs == 0 && (snap.retired || r.predStopped) {
		removeFile = snap.path
	}
	if r.predStopped && r.predDir != "" && r.predActiveRefs == 0 {
		removeDir = r.predDir
		r.predDir = ""
	}
	r.predMu.Unlock()
	if removeFile != "" {
		_ = os.Remove(removeFile)
	}
	if removeDir != "" {
		_ = os.RemoveAll(removeDir)
	}
}

func (r *running) invalidatePredSnapshot(dbKey string, snap *sqlitePredSnapshot) {
	if snap == nil {
		return
	}
	r.predMu.Lock()
	if cur := r.predCache[dbKey]; cur == snap {
		delete(r.predCache, dbKey)
		snap.retired = true
	}
	r.predMu.Unlock()
}

func (r *running) clearPredCache() {
	r.predMu.Lock()
	r.predStopped = true
	var removeFiles []string
	for _, snap := range r.predCache {
		snap.retired = true
		if snap.refs == 0 && snap.path != "" {
			removeFiles = append(removeFiles, snap.path)
		}
	}
	r.predCache = nil
	var removeDir string
	if r.predDir != "" && r.predActiveRefs == 0 {
		removeDir = r.predDir
		r.predDir = ""
	}
	r.predMu.Unlock()
	for _, p := range removeFiles {
		_ = os.Remove(p)
	}
	if removeDir != "" {
		_ = os.RemoveAll(removeDir)
	}
}

var sqliteJournalMagic = [8]byte{0xd9, 0xd5, 0x05, 0xf9, 0x20, 0xa1, 0x63, 0xd7}

func readSQLiteHeader(path string) ([100]byte, os.FileInfo, bool, error) {
	var buf [100]byte
	f, err := openRegularReadOnly(path)
	if errors.Is(err, os.ErrNotExist) {
		return buf, nil, false, nil
	}
	if err != nil {
		return buf, nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return buf, nil, false, err
	}
	if !info.Mode().IsRegular() {
		return buf, nil, false, nil
	}
	n, err := io.ReadFull(f, buf[:])
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		if n < len(buf) {
			return [100]byte{}, nil, false, nil
		}
	}
	if err != nil {
		return [100]byte{}, nil, false, err
	}
	return buf, info, true, nil
}

func hasActiveJournal(path string) (bool, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		if isTransientJournalOpenErr(err) {
			return true, nil
		}
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return false, nil
	}
	f, err := openRegularReadOnly(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		if isTransientJournalOpenErr(err) {
			return true, nil
		}
		return false, err
	}
	defer f.Close()
	var hdr [28]byte
	n, err := io.ReadFull(f, hdr[:])
	if errors.Is(err, io.EOF) && n == 0 {
		return false, nil
	}
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return false, err
	}
	if n >= len(sqliteJournalMagic) && bytes.Equal(hdr[:len(sqliteJournalMagic)], sqliteJournalMagic[:]) {
		return true, nil
	}
	for _, b := range hdr[:n] {
		if b != 0 {
			return true, nil
		}
	}
	return false, nil
}

func sqliteFileUnchanged(path string, before os.FileInfo, beforeHdr [100]byte) (bool, error) {
	activeJournal, err := hasActiveJournal(path + "-journal")
	if err != nil {
		return false, err
	}
	if activeJournal {
		return false, nil
	}
	locked, err := hasSQLiteExclusiveLock(path)
	if err != nil {
		return false, err
	}
	if locked {
		return false, nil
	}
	hdr, after, exists, err := readSQLiteHeader(path)
	if err != nil {
		return false, err
	}
	if !exists || !os.SameFile(before, after) || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) || hdr != beforeHdr {
		return false, nil
	}
	return true, nil
}

func queryPredicateSQLite(ctx context.Context, dsn, query string) (bool, error) {
	matched, _, err := queryPredicateSQLiteTransient(ctx, dsn, query)
	return matched, err
}

func queryPredicateSQLiteTransient(ctx context.Context, dsn, query string) (bool, bool, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		if ctx.Err() != nil {
			return false, false, ctx.Err()
		}
		return false, false, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		if ctx.Err() != nil {
			return false, false, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return false, false, err
		}
		if isSQLiteBusyError(err) {
			return false, true, nil
		}
		if isSQLiteCorruptError(err) {
			return false, true, fmt.Errorf("%w: %v", state.ErrInvalidPredicate, err)
		}
		return false, false, fmt.Errorf("%w: %v", state.ErrInvalidPredicate, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		if ctx.Err() != nil {
			return false, false, ctx.Err()
		}
		if isSQLiteBusyError(err) {
			return false, true, nil
		}
		return false, true, fmt.Errorf("%w: %v", state.ErrInvalidPredicate, err)
	}
	for rows.Next() {
		if len(cols) != 1 {
			return true, false, nil
		}
		var val any
		if err := rows.Scan(&val); err != nil {
			if ctx.Err() != nil {
				return false, false, ctx.Err()
			}
			if isSQLiteBusyError(err) {
				return false, true, nil
			}
			return false, true, fmt.Errorf("%w: %v", state.ErrInvalidPredicate, err)
		}
		if state.ValueTruthy(normalize(val)) {
			return true, false, nil
		}
	}
	if err := rows.Err(); err != nil {
		if ctx.Err() != nil {
			return false, false, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return false, false, err
		}
		if isSQLiteBusyError(err) {
			return false, true, nil
		}
		return false, true, fmt.Errorf("%w: %v", state.ErrInvalidPredicate, err)
	}
	return false, false, nil
}

func isSQLiteBusyError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "database table is locked") ||
		strings.Contains(msg, "sqlite_busy")
}

func isSQLiteCorruptError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "malformed") ||
		strings.Contains(msg, "not a database") ||
		strings.Contains(msg, "corrupt") ||
		strings.Contains(msg, "no such table")
}

func sqlitePredicateDSN(path string) string {
	esc := strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23")
	if isUNC(path) {
		return "file:" + esc.Replace(path) + "?mode=ro&_pragma=busy_timeout(100)&_pragma=query_only(1)"
	}
	return "file:" + esc.Replace(filepath.ToSlash(path)) + "?mode=ro&_pragma=busy_timeout(100)&_pragma=query_only(1)"
}

func sqlitePredicateImmutableDSN(path string) string {
	esc := strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23")
	if isUNC(path) {
		return "file:" + esc.Replace(path) + "?mode=ro&immutable=1&_pragma=query_only(1)"
	}
	return "file:" + esc.Replace(filepath.ToSlash(path)) + "?mode=ro&immutable=1&_pragma=query_only(1)"
}

func (s State) DumpReadOnly(ctx context.Context, dir string, log io.Writer) ([]state.Table, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return state.DumpCloned(ctx, s, dir, log)
	}
	if canReadDirectly(dir, s.Databases) {
		return dumpDir(ctx, dir, s.Databases, true)
	}
	return dumpCopiedFiles(ctx, dir, s.Databases)
}

func dumpCopiedFiles(ctx context.Context, dir string, databases []string) ([]state.Table, error) {
	tmp, err := os.MkdirTemp("", "doppel-sqlite-dump-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	for _, name := range databases {
		clean := filepath.Clean(name)
		if !filepath.IsLocal(clean) {
			return nil, fmt.Errorf("%s: invalid database path", name)
		}
		resolved, viaAbs, ok, err := resolveInClone(dir, clean)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if !ok {
			continue
		}
		dst := filepath.Join(tmp, clean)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return nil, err
		}
		if err := copyRegularFile(resolved, dst); err != nil {
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, errSkipSpecial) {
				continue
			}
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			var sidecarSrc string
			switch {
			case runtime.GOOS == "windows":
				sres, _, sok, serr := resolveInClone(dir, clean+suffix)
				if serr != nil {
					return nil, fmt.Errorf("%s%s: %w", name, suffix, serr)
				}
				if !sok {
					continue
				}
				sidecarSrc = sres
			case viaAbs:
				sidecarSrc = resolved + suffix
			default:
				relResolved, rerr := filepath.Rel(dir, resolved)
				if rerr != nil {
					return nil, fmt.Errorf("%s%s: %w", name, suffix, rerr)
				}
				sres, _, sok, serr := resolveInClone(dir, relResolved+suffix)
				if serr != nil {
					return nil, fmt.Errorf("%s%s: %w", name, suffix, serr)
				}
				if !sok {
					continue
				}
				sidecarSrc = sres
			}
			if err := copyRegularFile(sidecarSrc, dst+suffix); err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errSkipSpecial) {
				return nil, fmt.Errorf("%s%s: %w", name, suffix, err)
			}
		}
	}
	return dumpDir(ctx, tmp, databases, false)
}

func splitPathComponents(p string) []string {
	if runtime.GOOS == "windows" {
		p = strings.ReplaceAll(p, `\`, "/")
	}
	var parts []string
	for _, part := range strings.Split(p, "/") {
		if part != "" {
			parts = append(parts, part)
		}
	}
	return parts
}

func isRootedPath(p string) bool {
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") {
		return true
	}
	return runtime.GOOS == "windows" && strings.HasPrefix(p, `\`)
}

func resolveInClone(dir, relPath string) (resolved string, viaAbs bool, ok bool, err error) {
	pending := splitPathComponents(relPath)
	var stack []string
	hops := 0
	for len(pending) > 0 {
		part := pending[0]
		pending = pending[1:]
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			if len(stack) == 0 {
				return "", false, false, nil
			}
			stack = stack[:len(stack)-1]
			continue
		}
		cur := filepath.Join(append([]string{dir}, append(stack, part)...)...)
		info, lerr := os.Lstat(cur)
		if errors.Is(lerr, os.ErrNotExist) {
			return "", false, false, nil
		}
		if lerr != nil {
			return "", false, false, lerr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			hops++
			if hops > 40 {
				return "", false, false, nil
			}
			target, rerr := os.Readlink(cur)
			if rerr != nil {
				return "", false, false, rerr
			}
			if isRootedPath(target) {
				full := target
				sep := string(filepath.Separator)
				for _, p := range pending {
					if !strings.HasSuffix(full, sep) && (runtime.GOOS != "windows" || !strings.HasSuffix(full, "/")) {
						full += sep
					}
					full += p
				}
				final, eerr := filepath.EvalSymlinks(full)
				if errors.Is(eerr, os.ErrNotExist) {
					return "", true, false, nil
				}
				if eerr != nil {
					return "", true, false, eerr
				}
				return final, true, true, nil
			}
			tparts := splitPathComponents(target)
			next := make([]string, 0, len(tparts)+len(pending))
			next = append(next, tparts...)
			next = append(next, pending...)
			pending = next
			continue
		}
		stack = append(stack, part)
	}
	return filepath.Join(append([]string{dir}, stack...)...), false, true, nil
}

var (
	errSkipSpecial   = errors.New("non-regular file")
	errSourceMissing = errors.New("source file does not exist")
)

func copyRegularFile(src, dst string) error {
	return copyRegularFileContext(context.Background(), src, dst)
}

func copyRegularFileContext(ctx context.Context, src, dst string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Stat(src)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.Join(errSourceMissing, err)
		}
		return err
	}
	if !info.Mode().IsRegular() {
		return errSkipSpecial
	}
	in, err := openRegularReadOnly(src)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.Join(errSourceMissing, err)
		}
		return err
	}
	defer in.Close()
	finfo, err := in.Stat()
	if err != nil {
		return err
	}
	if !finfo.Mode().IsRegular() {
		return errSkipSpecial
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	copyErr := copyWithContext(ctx, out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func copyWithContext(ctx context.Context, dst io.Writer, src io.Reader) error {
	if f, ok := dst.(*os.File); ok {
		if _, ok := src.(*os.File); ok {
			if ctx.Done() == nil {
				_, err := io.Copy(f, src)
				return err
			}
			const chunk = 8 << 20
			for {
				if err := ctx.Err(); err != nil {
					return err
				}
				_, err := io.CopyN(f, src, chunk)
				if errors.Is(err, io.EOF) {
					return nil
				}
				if err != nil {
					return err
				}
			}
		}
	}
	buf := make([]byte, 64<<10)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		nr, rerr := src.Read(buf)
		if nr > 0 {
			if _, werr := dst.Write(buf[:nr]); werr != nil {
				return werr
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return nil
			}
			return rerr
		}
	}
}

func isUNC(path string) bool {
	return strings.HasPrefix(path, `\\`) || strings.HasPrefix(path, "//")
}

func canReadDirectly(dir string, databases []string) bool {
	if isUNC(dir) {
		return false
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	for _, name := range databases {
		clean := filepath.Clean(name)
		if !filepath.IsLocal(clean) {
			return false
		}
		if isUNC(filepath.Join(dir, clean)) {
			return false
		}
		for parent := filepath.Dir(clean); parent != "." && parent != ""; parent = filepath.Dir(parent) {
			pinfo, err := root.Lstat(parent)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					break
				}
				return false
			}
			if !pinfo.IsDir() {
				return false
			}
		}
		info, err := root.Lstat(clean)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return false
			}
		} else if !info.Mode().IsRegular() {
			return false
		}
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			if _, err := root.Lstat(clean + suffix); !errors.Is(err, os.ErrNotExist) {
				return false
			}
		}
	}
	return true
}

func dumpDir(ctx context.Context, dir string, databases []string, immutable bool) ([]state.Table, error) {
	var all []state.Table
	for _, name := range databases {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); os.IsNotExist(err) {
			continue
		}
		tables, err := dumpFile(ctx, path, immutable)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if len(databases) > 1 {
			qualifyTables(name, tables)
		}
		all = append(all, tables...)
	}
	return all, nil
}

func qualifyTables(database string, tables []state.Table) {
	prefix := strings.TrimSuffix(database, filepath.Ext(database)) + "."
	for i := range tables {
		tables[i].Name = prefix + tables[i].Name
	}
}

func quote(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func sqliteDSN(path string, immutable bool) string {
	esc := strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23")
	if isUNC(path) {
		if immutable {
			return "file:" + esc.Replace(path) + "?mode=ro&immutable=1"
		}
		return "file:" + esc.Replace(path) + "?_pragma=busy_timeout(5000)"
	}
	escaped := esc.Replace(filepath.ToSlash(path))
	if immutable {
		return "file:" + escaped + "?mode=ro&immutable=1"
	}
	return "file:" + escaped + "?_pragma=busy_timeout(5000)"
}

func dumpFile(ctx context.Context, path string, immutable bool) ([]state.Table, error) {
	db, err := sql.Open("sqlite", sqliteDSN(path, immutable))
	if err != nil {
		return nil, err
	}
	defer db.Close()
	names, err := queryStrings(ctx, db, "SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		return nil, err
	}
	var tables []state.Table
	for _, name := range names {
		key, err := primaryKey(ctx, db, name)
		if err != nil {
			return nil, err
		}
		cols, rows, err := dumpRows(ctx, db, name)
		if err != nil {
			return nil, fmt.Errorf("table %s: %w", name, err)
		}
		tables = append(tables, state.Table{Name: name, Key: key, Columns: cols, Rows: rows})
	}
	return tables, nil
}

func queryStrings(ctx context.Context, db *sql.DB, query string) ([]string, error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, func(r *sql.Rows) (s string, err error) {
		err = r.Scan(&s)
		return
	})
}

func scanAll[T any](rows *sql.Rows, scan func(*sql.Rows) (T, error)) ([]T, error) {
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func primaryKey(ctx context.Context, db *sql.DB, table string) ([]string, error) {
	rows, err := db.QueryContext(ctx, "SELECT name, pk FROM pragma_table_info(?) WHERE pk > 0 ORDER BY pk", table)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, func(r *sql.Rows) (name string, err error) {
		var pk int
		err = r.Scan(&name, &pk)
		return
	})
}

func dumpRows(ctx context.Context, db *sql.DB, table string) ([]string, []state.Row, error) {
	return queryRows(ctx, db, "SELECT * FROM "+quote(table))
}

func queryRows(ctx context.Context, db *sql.DB, query string, args ...any) ([]string, []state.Row, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, nil, err
	}
	values := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range values {
		ptrs[i] = &values[i]
	}
	out, err := scanAll(rows, func(r *sql.Rows) (state.Row, error) {
		if err := r.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := make(state.Row, len(cols))
		for i, c := range cols {
			row[c] = normalize(values[i])
		}
		return row, nil
	})
	return cols, out, err
}

func normalize(v any) any {
	switch v := v.(type) {
	case nil, string, bool:
		return v
	case int64:
		return json.Number(strconv.FormatInt(v, 10))
	case float64:
		return json.Number(strconv.FormatFloat(v, 'g', -1, 64))
	case []byte:
		if utf8.Valid(v) {
			return string(v)
		}
		return "base64:" + base64.StdEncoding.EncodeToString(v)
	default:
		return fmt.Sprint(v)
	}
}
