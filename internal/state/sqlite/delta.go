package sqlite

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/LynnfiniteOrg/doppel/internal/state"
)

const (
	minDeltaBytes = 128 << 10
	walMagicLE    = 0x377f0682
	walMagicBE    = 0x377f0683
	walFormatVer  = 3007000
	walHeaderSize = 32
)

func (s State) DumpDelta(ctx context.Context, beforeDir, afterDir string) (before, after []state.Table, ok bool) {
	if ctx.Err() != nil || len(s.Databases) == 0 || isUNC(beforeDir) || isUNC(afterDir) {
		return nil, nil, false
	}
	beforeRoot, err := openDeltaDir(beforeDir)
	if err != nil {
		return nil, nil, false
	}
	defer beforeRoot.Close()
	afterRoot, err := openDeltaDir(afterDir)
	if err != nil {
		return nil, nil, false
	}
	defer afterRoot.Close()

	var (
		stageMu    sync.Mutex
		stagedRoot string
	)
	defer func() {
		if stagedRoot != "" {
			_ = os.RemoveAll(stagedRoot)
		}
	}()
	allocStage := func(label string) (string, error) {
		stageMu.Lock()
		defer stageMu.Unlock()
		if stagedRoot == "" {
			dir, err := os.MkdirTemp("", "doppel-sqlite-delta-")
			if err != nil {
				return "", err
			}
			stagedRoot = dir
		}
		dir := filepath.Join(stagedRoot, label)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", err
		}
		return dir, nil
	}

	minBytes := int64(minDeltaBytes)
	if len(s.Databases) > 1 {
		minBytes = 0
	}

	type dbResult struct {
		before, after []state.Table
		sparse        bool
		ok            bool
	}
	results := make([]dbResult, len(s.Databases))
	subCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	process := func(idx int) {
		name := s.Databases[idx]
		bSrc, ok := prepareDeltaSource(subCtx, beforeRoot, beforeDir, name, minBytes, func() (string, error) {
			return allocStage(fmt.Sprintf("before-%d", idx))
		})
		if !ok {
			cancel()
			return
		}
		aSrc, ok := prepareDeltaSource(subCtx, afterRoot, afterDir, name, minBytes, func() (string, error) {
			return allocStage(fmt.Sprintf("after-%d", idx))
		})
		if !ok {
			cancel()
			return
		}
		left, right, sparse, ok := deltaFile(subCtx, bSrc.readPath, aSrc.readPath, minBytes)
		if !ok || !bSrc.verifyUnchanged() || !aSrc.verifyUnchanged() {
			cancel()
			return
		}
		if len(s.Databases) > 1 {
			qualifyTables(name, left)
			qualifyTables(name, right)
		}
		results[idx] = dbResult{before: left, after: right, sparse: sparse, ok: true}
	}

	if len(s.Databases) == 1 {
		process(0)
	} else {
		jobs := make(chan int, len(s.Databases))
		for i := range s.Databases {
			jobs <- i
		}
		close(jobs)
		var wg sync.WaitGroup
		workers := min(len(s.Databases), 4, runtime.GOMAXPROCS(0))
		for range max(1, workers) {
			wg.Go(func() {
				for idx := range jobs {
					if subCtx.Err() != nil {
						return
					}
					process(idx)
				}
			})
		}
		wg.Wait()
	}

	if ctx.Err() != nil {
		return nil, nil, false
	}
	anySparse := false
	for _, r := range results {
		if !r.ok {
			return nil, nil, false
		}
		if r.sparse {
			anySparse = true
		}
		before = append(before, r.before...)
		after = append(after, r.after...)
	}
	if !anySparse {
		return nil, nil, false
	}
	return before, after, true
}

func openDeltaDir(dir string) (*os.Root, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, os.ErrInvalid
	}
	return os.OpenRoot(dir)
}

type deltaSource struct {
	root      *os.Root
	dir       string
	clean     string
	readPath  string
	dbInfo    os.FileInfo
	dbHeader  [100]byte
	hasWAL    bool
	walInfo   os.FileInfo
	walHeader [walHeaderSize]byte
	hasSHM    bool
	shmInfo   os.FileInfo
}

func prepareDeltaSource(ctx context.Context, root *os.Root, dir, name string, minBytes int64, stageDir func() (string, error)) (*deltaSource, bool) {
	if ctx.Err() != nil {
		return nil, false
	}
	clean := filepath.Clean(name)
	if !filepath.IsLocal(clean) || isUNC(filepath.Join(dir, clean)) {
		return nil, false
	}
	for parent := filepath.Dir(clean); parent != "." && parent != ""; parent = filepath.Dir(parent) {
		pinfo, err := root.Lstat(parent)
		if err != nil || !pinfo.IsDir() {
			return nil, false
		}
	}
	dbInfo, err := root.Lstat(clean)
	if err != nil || !dbInfo.Mode().IsRegular() || dbInfo.Size() < minBytes {
		return nil, false
	}
	if _, err := root.Lstat(clean + "-journal"); !errors.Is(err, os.ErrNotExist) {
		return nil, false
	}
	origPath := filepath.Join(dir, clean)
	walInfo, walErr := root.Lstat(clean + "-wal")
	shmInfo, shmErr := root.Lstat(clean + "-shm")
	hasWAL := walErr == nil
	hasSHM := shmErr == nil
	if !hasWAL && !errors.Is(walErr, os.ErrNotExist) {
		return nil, false
	}
	if !hasSHM && !errors.Is(shmErr, os.ErrNotExist) {
		return nil, false
	}
	if !hasWAL && !hasSHM {
		return &deltaSource{
			root:     root,
			dir:      dir,
			clean:    clean,
			readPath: origPath,
			dbInfo:   dbInfo,
		}, true
	}
	if !hasWAL || !walInfo.Mode().IsRegular() || hasSHM && !shmInfo.Mode().IsRegular() {
		return nil, false
	}
	if hasSHM && walInfo.Size() <= walHeaderSize {
		return nil, false
	}
	header, hdrInfo, exists, err := readSQLiteHeader(origPath)
	if err != nil || !exists || !os.SameFile(dbInfo, hdrInfo) || hdrInfo.Size() != dbInfo.Size() || !hdrInfo.ModTime().Equal(dbInfo.ModTime()) {
		return nil, false
	}
	pageSize, ok := validSQLiteHeader(header, dbInfo.Size())
	if !ok || header[18] != 2 || header[19] != 2 {
		return nil, false
	}
	if locked, err := hasSQLiteExclusiveLock(origPath); err != nil || locked {
		return nil, false
	}
	if walInfo.Size() == 0 {
		return &deltaSource{
			root:     root,
			dir:      dir,
			clean:    clean,
			readPath: origPath,
			dbInfo:   dbInfo,
			dbHeader: header,
			hasWAL:   true,
			walInfo:  walInfo,
			hasSHM:   hasSHM,
			shmInfo:  shmInfo,
		}, true
	}
	if walInfo.Size() < walHeaderSize {
		return nil, false
	}
	walHdr, walHdrInfo, ok := readWALHeader(origPath + "-wal")
	if !ok || !os.SameFile(walInfo, walHdrInfo) || walHdrInfo.Size() != walInfo.Size() || !walHdrInfo.ModTime().Equal(walInfo.ModTime()) {
		return nil, false
	}
	if !validWALHeader(walHdr, pageSize) {
		return nil, false
	}
	frameSize := int64(24 + pageSize)
	if (walInfo.Size()-walHeaderSize)%frameSize != 0 {
		return nil, false
	}
	if walInfo.Size() == walHeaderSize {
		return &deltaSource{
			root:      root,
			dir:       dir,
			clean:     clean,
			readPath:  origPath,
			dbInfo:    dbInfo,
			dbHeader:  header,
			hasWAL:    true,
			walInfo:   walInfo,
			walHeader: walHdr,
			hasSHM:    hasSHM,
			shmInfo:   shmInfo,
		}, true
	}
	staged, err := stageDir()
	if err != nil {
		return nil, false
	}
	copyPath := filepath.Join(staged, clean)
	if dirPart := filepath.Dir(copyPath); dirPart != staged {
		if err := os.MkdirAll(dirPart, 0o700); err != nil {
			return nil, false
		}
	}
	src := &deltaSource{
		root:      root,
		dir:       dir,
		clean:     clean,
		readPath:  copyPath,
		dbInfo:    dbInfo,
		dbHeader:  header,
		hasWAL:    true,
		walInfo:   walInfo,
		walHeader: walHdr,
		hasSHM:    hasSHM,
		shmInfo:   shmInfo,
	}
	if !checkpointCopy(ctx, origPath, copyPath, src.verifyUnchanged) || !canReadDirectly(staged, []string{clean}) {
		return nil, false
	}
	return src, true
}

func (s *deltaSource) verifyUnchanged() bool {
	if _, err := s.root.Lstat(s.clean + "-journal"); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	if !s.hasWAL {
		info, err := s.root.Lstat(s.clean)
		if err != nil || !info.Mode().IsRegular() || !os.SameFile(s.dbInfo, info) {
			return false
		}
		if _, err := s.root.Lstat(s.clean + "-wal"); !errors.Is(err, os.ErrNotExist) {
			return false
		}
		if _, err := s.root.Lstat(s.clean + "-shm"); !errors.Is(err, os.ErrNotExist) {
			return false
		}
		return true
	}
	origPath := filepath.Join(s.dir, s.clean)
	if same, err := sqliteFileUnchanged(origPath, s.dbInfo, s.dbHeader); err != nil || !same {
		return false
	}
	walInfo, err := s.root.Lstat(s.clean + "-wal")
	if err != nil || !os.SameFile(s.walInfo, walInfo) || walInfo.Size() != s.walInfo.Size() || !walInfo.ModTime().Equal(s.walInfo.ModTime()) {
		return false
	}
	if s.walInfo.Size() == walHeaderSize {
		walHdr, walHdrInfo, ok := readWALHeader(origPath + "-wal")
		if !ok || !os.SameFile(s.walInfo, walHdrInfo) || walHdrInfo.Size() != walHeaderSize || walHdr != s.walHeader {
			return false
		}
	}
	shmInfo, shmErr := s.root.Lstat(s.clean + "-shm")
	if !s.hasSHM {
		if !errors.Is(shmErr, os.ErrNotExist) {
			return false
		}
	} else {
		if shmErr != nil || !os.SameFile(s.shmInfo, shmInfo) || shmInfo.Size() != s.shmInfo.Size() || !shmInfo.ModTime().Equal(s.shmInfo.ModTime()) {
			return false
		}
	}
	return true
}

func readWALHeader(path string) ([walHeaderSize]byte, os.FileInfo, bool) {
	var hdr [walHeaderSize]byte
	f, err := openRegularReadOnly(path)
	if err != nil {
		return hdr, nil, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < walHeaderSize {
		return hdr, nil, false
	}
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return hdr, nil, false
	}
	return hdr, info, true
}

func validWALHeader(hdr [walHeaderSize]byte, pageSize int) bool {
	magic := binary.BigEndian.Uint32(hdr[0:4])
	if magic != walMagicLE && magic != walMagicBE {
		return false
	}
	if binary.BigEndian.Uint32(hdr[4:8]) != walFormatVer {
		return false
	}
	if int(binary.BigEndian.Uint32(hdr[8:12])) != pageSize {
		return false
	}
	s0, s1 := walChecksum(hdr[:24], magic == walMagicBE)
	return s0 == binary.BigEndian.Uint32(hdr[24:28]) && s1 == binary.BigEndian.Uint32(hdr[28:32])
}

func walChecksum(data []byte, bigEndian bool) (s0, s1 uint32) {
	for i := 0; i+8 <= len(data); i += 8 {
		var x0, x1 uint32
		if bigEndian {
			x0 = binary.BigEndian.Uint32(data[i:])
			x1 = binary.BigEndian.Uint32(data[i+4:])
		} else {
			x0 = binary.LittleEndian.Uint32(data[i:])
			x1 = binary.LittleEndian.Uint32(data[i+4:])
		}
		s0 += x0 + s1
		s1 += x1 + s0
	}
	return s0, s1
}

func checkpointCopy(ctx context.Context, origPath, copyPath string, verifyUnchanged func() bool) bool {
	for _, suffix := range []string{"", "-wal"} {
		if copyRegularFileContext(ctx, origPath+suffix, copyPath+suffix) != nil {
			return false
		}
	}
	if !verifyUnchanged() {
		return false
	}
	db, err := sql.Open("sqlite", sqliteDSN(copyPath, false)+"&_pragma=synchronous(OFF)")
	if err != nil {
		return false
	}
	var busy, frames, done int
	err = db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(FULL)").Scan(&busy, &frames, &done)
	return db.Close() == nil && err == nil && busy == 0 && frames > 0 && done == frames
}

type deltaDB struct {
	db       *sql.DB
	file     *os.File
	header   [100]byte
	info     os.FileInfo
	pageSize int
}

func validSQLiteHeader(header [100]byte, fileSize int64) (int, bool) {
	if string(header[:16]) != "SQLite format 3\x00" {
		return 0, false
	}
	if header[18] != header[19] || (header[19] != 1 && header[19] != 2) || header[20] != 0 || header[21] != 64 || header[22] != 32 || header[23] != 32 {
		return 0, false
	}
	changeCounter := binary.BigEndian.Uint32(header[24:])
	schemaFormat := binary.BigEndian.Uint32(header[44:])
	encoding := binary.BigEndian.Uint32(header[56:])
	if schemaFormat != 4 || encoding != 1 || changeCounter != binary.BigEndian.Uint32(header[92:]) {
		return 0, false
	}
	size := int(binary.BigEndian.Uint16(header[16:]))
	if size == 1 {
		size = 65536
	}
	if size < 512 || size&(size-1) != 0 || fileSize != int64(binary.BigEndian.Uint32(header[28:]))*int64(size) {
		return 0, false
	}
	return size, true
}

func openDeltaDB(path string, minBytes int64) (*deltaDB, bool) {
	header, info, exists, err := readSQLiteHeader(path)
	if err != nil || !exists || info.Size() < minBytes {
		return nil, false
	}
	size, ok := validSQLiteHeader(header, info.Size())
	if !ok {
		return nil, false
	}
	f, err := openRegularReadOnly(path)
	if err != nil {
		return nil, false
	}
	db, err := sql.Open("sqlite", sqliteDSN(path, true))
	if err != nil {
		f.Close()
		return nil, false
	}
	return &deltaDB{db: db, file: f, header: header, info: info, pageSize: size}, true
}

func (d *deltaDB) close() {
	d.db.Close()
	d.file.Close()
}

type deltaTable struct {
	state.Table
	root          uint32
	sql           string
	textKey       bool
	integerKey    bool
	unsupported   bool
	before, after []rowSpan
	sparse        bool
}

func (d *deltaDB) tables(ctx context.Context) ([]deltaTable, error) {
	var shadowed bool
	if err := d.db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM sqlite_master WHERE type IN ('table','view')
		AND name COLLATE NOCASE IN ('pragma_table_info','pragma_table_xinfo','pragma_index_list')
	)`).Scan(&shadowed); err != nil {
		return nil, err
	}
	if shadowed {
		return nil, sql.ErrNoRows
	}
	rows, err := d.db.QueryContext(ctx, "SELECT name, rootpage, sql FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		return nil, err
	}
	return scanAll(rows, func(r *sql.Rows) (t deltaTable, err error) {
		err = r.Scan(&t.Name, &t.root, &t.sql)
		return
	})
}

func deltaFile(ctx context.Context, beforePath, afterPath string, minBytes int64) (before, after []state.Table, sparse, ok bool) {
	a, ok := openDeltaDB(beforePath, minBytes)
	if !ok {
		return nil, nil, false, false
	}
	defer a.close()
	b, ok := openDeltaDB(afterPath, minBytes)
	if !ok {
		return nil, nil, false, false
	}
	defer b.close()
	tables, err := a.tables(ctx)
	if err != nil {
		return nil, nil, false, false
	}
	other, err := b.tables(ctx)
	if err != nil || len(tables) != len(other) || a.pageSize != b.pageSize {
		return nil, nil, false, false
	}
	for i, t := range tables {
		if t.Name != other[i].Name || t.sql != other[i].sql {
			return nil, nil, false, false
		}
	}
	if !a.loadColumns(ctx, tables) {
		return nil, nil, false, false
	}
	sparse = planDelta(ctx, a, b, tables, other)
	if !sparse && minBytes > 0 {
		return nil, nil, false, false
	}
	for _, t := range tables {
		if t.unsupported || len(t.Key) > 1 {
			t.Key, err = primaryKey(ctx, a.db, t.Name)
			if err != nil {
				return nil, nil, false, false
			}
		}
		x, err := a.dumpTable(ctx, t.Table, t.before, t.sparse)
		if err != nil {
			return nil, nil, false, false
		}
		y, err := b.dumpTable(ctx, t.Table, t.after, t.sparse)
		if err != nil {
			return nil, nil, false, false
		}
		before, after = append(before, x), append(after, y)
	}
	for _, d := range []*deltaDB{a, b} {
		if same, err := sqliteFileUnchanged(d.file.Name(), d.info, d.header); err != nil || !same {
			return nil, nil, false, false
		}
	}
	return before, after, sparse, true
}

func (d *deltaDB) loadColumns(ctx context.Context, tables []deltaTable) bool {
	rows, err := d.db.QueryContext(ctx, `SELECT m.name, c.name, c.pk, c.hidden,
		CASE WHEN c.pk=1 THEN upper(c.type) ELSE '' END,
		CASE WHEN c.pk=1 AND upper(c.type)='INTEGER' THEN NOT EXISTS(
			SELECT 1 FROM pragma_index_list(m.name) WHERE origin='pk'
		) ELSE 0 END
		FROM sqlite_master m JOIN pragma_table_xinfo(m.name) c
		WHERE m.type='table' AND m.name NOT LIKE 'sqlite_%' ORDER BY m.name, c.cid`)
	if err != nil {
		return false
	}
	defer rows.Close()
	var t *deltaTable
	for rows.Next() {
		var name, column, typ string
		var pk, hidden int
		var rowidAlias bool
		if err := rows.Scan(&name, &column, &pk, &hidden, &typ, &rowidAlias); err != nil {
			return false
		}
		if t == nil || name != t.Name {
			if len(tables) == 0 || tables[0].Name != name {
				return false
			}
			t = &tables[0]
			tables = tables[1:]
		}
		if hidden != 0 || strings.EqualFold(column, "_rowid_") {
			t.unsupported = true
		}
		if pk > 0 {
			t.Key = append(t.Key, column)
			t.integerKey = rowidAlias
			t.textKey = len(t.Columns) == 0 && (typ == "TEXT" || typ == "VARCHAR" || strings.HasPrefix(typ, "VARCHAR("))
		}
		t.Columns = append(t.Columns, column)
	}
	return rows.Err() == nil && len(tables) == 0
}

func planDelta(ctx context.Context, a, b *deltaDB, tables, other []deltaTable) bool {
	jobs := make(chan *deltaTable, len(tables))
	for i := range tables {
		t := &tables[i]
		if !t.unsupported && len(t.Key) == 1 && (t.textKey || t.integerKey) && t.root > 1 && t.root == other[i].root {
			jobs <- t
		}
	}
	close(jobs)
	var wg sync.WaitGroup
	for range min(3, runtime.GOMAXPROCS(0), len(jobs)) {
		wg.Go(func() {
			x, y := a.pages(), b.pages()
			for t := range jobs {
				t.before, t.after, t.sparse = changedSpans(ctx, x, y, t.root, t.textKey)
			}
		})
	}
	wg.Wait()
	return slices.ContainsFunc(tables, func(t deltaTable) bool { return t.sparse })
}

func (d *deltaDB) dumpTable(ctx context.Context, t state.Table, spans []rowSpan, sparse bool) (state.Table, error) {
	if !sparse {
		var err error
		t.Columns, t.Rows, err = dumpRows(ctx, d.db, t.Name)
		return t, err
	}
	slices.SortFunc(spans, func(a, b rowSpan) int { return cmp.Compare(a.first, b.first) })
	query := "SELECT * FROM " + quote(t.Name) + " WHERE _rowid_ BETWEEN ? AND ? ORDER BY _rowid_"
	for _, span := range spans {
		cols, rows, err := queryRows(ctx, d.db, query, span.first, span.last)
		if err != nil {
			return t, err
		}
		if len(rows) != span.count || !slices.Equal(cols, t.Columns) {
			return t, sql.ErrNoRows
		}
		t.Rows = append(t.Rows, rows...)
	}
	return t, nil
}
