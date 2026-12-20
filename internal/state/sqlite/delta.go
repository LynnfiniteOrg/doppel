package sqlite

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/LynnfiniteOrg/doppel/internal/state"
)

const minDeltaBytes = 128 << 10

func (s State) DumpDelta(ctx context.Context, beforeDir, afterDir string) (before, after []state.Table, ok bool) {
	direct := func(dir string) bool {
		info, err := os.Lstat(dir)
		return err == nil && info.IsDir() && canReadDirectly(dir, s.Databases)
	}
	if ctx.Err() != nil || len(s.Databases) == 0 || !direct(beforeDir) {
		return nil, nil, false
	}
	if !direct(afterDir) {
		if len(s.Databases) != 1 {
			return nil, nil, false
		}
		staged, err := os.MkdirTemp("", "doppel-sqlite-delta-")
		if err != nil {
			return nil, nil, false
		}
		defer os.RemoveAll(staged)
		if !checkpointCopy(ctx, afterDir, staged, s.Databases[0]) || !direct(staged) {
			return nil, nil, false
		}
		afterDir = staged
	}
	minBytes := int64(minDeltaBytes)
	if len(s.Databases) > 1 {
		minBytes = 0
	}
	for _, name := range s.Databases {
		left, right, ok := deltaFile(ctx, filepath.Join(beforeDir, name), filepath.Join(afterDir, name), minBytes)
		if !ok {
			return nil, nil, false
		}
		if len(s.Databases) > 1 {
			qualifyTables(name, left)
			qualifyTables(name, right)
		}
		before = append(before, left...)
		after = append(after, right...)
	}
	if ctx.Err() != nil || !direct(beforeDir) || !direct(afterDir) {
		return nil, nil, false
	}
	return before, after, true
}

func checkpointCopy(ctx context.Context, src, dst, name string) bool {
	if !filepath.IsLocal(name) || filepath.Base(name) != name || isUNC(src) {
		return false
	}
	if info, err := os.Lstat(src); err != nil || !info.IsDir() {
		return false
	}
	path, copyPath := filepath.Join(src, name), filepath.Join(dst, name)
	if _, err := os.Lstat(path + "-journal"); !os.IsNotExist(err) {
		return false
	}
	if shm, err := os.Lstat(path + "-shm"); err != nil || !shm.Mode().IsRegular() {
		return false
	}
	var original [2]os.FileInfo
	for i, suffix := range []string{"", "-wal"} {
		info, err := os.Lstat(path + suffix)
		if err != nil || !info.Mode().IsRegular() || info.Size() < 32 || i == 0 && info.Size() < minDeltaBytes {
			return false
		}
		original[i] = info
	}
	for _, suffix := range []string{"", "-wal"} {
		if copyRegularFileContext(ctx, path+suffix, copyPath+suffix) != nil {
			return false
		}
	}
	for i, suffix := range []string{"", "-wal"} {
		info, err := os.Lstat(path + suffix)
		if err != nil || !os.SameFile(original[i], info) || original[i].Size() != info.Size() || !original[i].ModTime().Equal(info.ModTime()) {
			return false
		}
	}
	if _, err := os.Lstat(path + "-journal"); !os.IsNotExist(err) {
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

func openDeltaDB(path string, minBytes int64) (*deltaDB, bool) {
	header, info, exists, err := readSQLiteHeader(path)
	if err != nil || !exists || info.Size() < minBytes || string(header[:16]) != "SQLite format 3\x00" {
		return nil, false
	}
	if header[18] != header[19] || (header[19] != 1 && header[19] != 2) || header[20] != 0 || header[21] != 64 || header[22] != 32 || header[23] != 32 {
		return nil, false
	}
	changeCounter := binary.BigEndian.Uint32(header[24:])
	schemaFormat := binary.BigEndian.Uint32(header[44:])
	encoding := binary.BigEndian.Uint32(header[56:])
	if schemaFormat != 4 || encoding != 1 || changeCounter != binary.BigEndian.Uint32(header[92:]) {
		return nil, false
	}
	size := int(binary.BigEndian.Uint16(header[16:]))
	if size == 1 {
		size = 65536
	}
	if size < 512 || size&(size-1) != 0 || info.Size() != int64(binary.BigEndian.Uint32(header[28:]))*int64(size) {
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

func deltaFile(ctx context.Context, beforePath, afterPath string, minBytes int64) (before, after []state.Table, ok bool) {
	a, ok := openDeltaDB(beforePath, minBytes)
	if !ok {
		return nil, nil, false
	}
	defer a.close()
	b, ok := openDeltaDB(afterPath, minBytes)
	if !ok {
		return nil, nil, false
	}
	defer b.close()
	tables, err := a.tables(ctx)
	if err != nil {
		return nil, nil, false
	}
	other, err := b.tables(ctx)
	if err != nil || len(tables) != len(other) || a.pageSize != b.pageSize {
		return nil, nil, false
	}
	for i, t := range tables {
		if t.Name != other[i].Name || t.sql != other[i].sql {
			return nil, nil, false
		}
	}
	if !a.loadColumns(ctx, tables) || !planDelta(ctx, a, b, tables, other) {
		return nil, nil, false
	}
	for _, t := range tables {
		if t.unsupported || len(t.Key) > 1 {
			t.Key, err = primaryKey(ctx, a.db, t.Name)
			if err != nil {
				return nil, nil, false
			}
		}
		x, err := a.dumpTable(ctx, t.Table, t.before, t.sparse)
		if err != nil {
			return nil, nil, false
		}
		y, err := b.dumpTable(ctx, t.Table, t.after, t.sparse)
		if err != nil {
			return nil, nil, false
		}
		before, after = append(before, x), append(after, y)
	}
	for _, d := range []*deltaDB{a, b} {
		if same, err := sqliteFileUnchanged(d.file.Name(), d.info, d.header); err != nil || !same {
			return nil, nil, false
		}
	}
	return before, after, true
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
