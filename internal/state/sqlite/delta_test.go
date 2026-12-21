package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/state"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func deltaExec(t testing.TB, path, query string) {
	t.Helper()
	db, err := sql.Open("sqlite", sqliteDSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(query)
	if closeErr := db.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func deltaFixture(t testing.TB, initial, edit string) (State, string, string) {
	t.Helper()
	a, b := t.TempDir(), t.TempDir()
	before, after := filepath.Join(a, "app.db"), filepath.Join(b, "app.db")
	deltaExec(t, before, initial)
	if err := copyRegularFile(before, after); err != nil {
		t.Fatal(err)
	}
	if edit != "" {
		deltaExec(t, after, edit)
	}
	return State{Databases: []string{"app.db"}}, a, b
}

func compareDelta(t *testing.T, s State, a, b string) ([]state.Table, []state.Table) {
	t.Helper()
	ctx := t.Context()
	left, right, ok := s.DumpDelta(ctx, a, b)
	if !ok {
		t.Fatal("DumpDelta declined the fixture")
	}
	load := func(path string, got []state.Table) []state.Table {
		t.Helper()
		all, err := s.DumpReadOnly(ctx, path, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(all) {
			t.Fatalf("table count %d, expected %d", len(got), len(all))
		}
		for i, table := range all {
			sparse := got[i]
			table.Rows, sparse.Rows = nil, nil
			if !reflect.DeepEqual(table, sparse) {
				t.Fatalf("metadata mismatch: %+v vs %+v", table, sparse)
			}
		}
		return all
	}
	before, after := load(a, left), load(b, right)
	got, want := diff.Compute(left, right), diff.Compute(before, after)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("delta differs from full dump: %d vs %d changes\ngot: %v\nwant: %v", got.Count(), want.Count(), got, want)
	}
	return left, right
}

const bookingsSQL = `
	CREATE TABLE bookings(id TEXT PRIMARY KEY, user_id TEXT, slot_id TEXT, status TEXT, amount_cents INTEGER, payment_intent_id TEXT, created_at TEXT, updated_at TEXT);
	CREATE INDEX bookings_payment_intent ON bookings(payment_intent_id);
	WITH RECURSIVE nums(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM nums WHERE i<%d)
	INSERT INTO bookings SELECT printf('booking_%%08d',i), printf('user_%%06d',i), printf('slot_%%08d',i),
		'confirmed', 4237, printf('pi_%%08d',i), '2026-06-03T10:00:00Z', '2026-06-03T10:00:00Z' FROM nums;`

const editBookings = `
	UPDATE bookings SET status='canceled' WHERE id='booking_00000321';
	UPDATE bookings SET id='changed-id' WHERE id='booking_00000789';
	DELETE FROM bookings WHERE id='booking_00000999';
	INSERT INTO bookings(id, status) VALUES('new-id','confirmed');`

func TestDumpDeltaMatchesFull(t *testing.T) {
	for _, size := range []int{512, 4096, 65536} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			s, a, b := deltaFixture(t, fmt.Sprintf("PRAGMA page_size=%d;"+bookingsSQL, size, 10000)+`
				CREATE TABLE untouched(id INTEGER PRIMARY KEY, notes TEXT);
				INSERT INTO untouched VALUES(1,'hello');
				CREATE TABLE "a""b"(v TEXT, id INTEGER PRIMARY KEY, raw BLOB);
				INSERT INTO "a""b" VALUES('min',-9223372036854775808,X'ffff'),('max',9223372036854775807,X'6869');
			`, editBookings+`
				UPDATE "a""b" SET v='new';
				INSERT INTO "a""b" VALUES('zero',0,NULL);
				UPDATE bookings SET rowid=-9000000000000000000 WHERE id='booking_00000007';
			`)
			for _, pair := range [][2]string{{a, b}, {b, a}, {a, a}} {
				left, right := compareDelta(t, s, pair[0], pair[1])
				for _, side := range [][]state.Table{left, right} {
					if len(side[1].Rows) >= 5000 || len(side[2].Rows) != 0 {
						t.Fatalf("expected sparse rows, got %d bookings and %d untouched", len(side[1].Rows), len(side[2].Rows))
					}
				}
			}
		})
	}
}

func TestDumpDeltaFullTables(t *testing.T) {
	s, a, b := deltaFixture(t, fmt.Sprintf(bookingsSQL, 2000)+`
		CREATE TABLE raw(id TEXT PRIMARY KEY, x INT);
		CREATE TABLE nulls(id TEXT PRIMARY KEY, x INT);
		CREATE TABLE badtext(id TEXT PRIMARY KEY, x INT);
		CREATE TABLE noid(id TEXT PRIMARY KEY, x INT) WITHOUT ROWID;
		CREATE TABLE multipart(id TEXT, n INT, x INT, PRIMARY KEY(id,n));
		CREATE TABLE keyless(x INT);
		CREATE TABLE generated(id TEXT PRIMARY KEY, x INT, y INT GENERATED ALWAYS AS (x+1) VIRTUAL);
		CREATE TABLE shadow(id INTEGER PRIMARY KEY, "_RoWiD_" TEXT, x INT);
		CREATE TABLE descending(id INTEGER PRIMARY KEY DESC, x INT);
		INSERT INTO raw VALUES ('a',1),(x'61',2);
		INSERT INTO nulls VALUES (NULL,1),(NULL,2);
		INSERT INTO badtext VALUES (CAST(x'80' AS TEXT),1),(CAST(x'ff' AS TEXT),2);
		INSERT INTO noid VALUES ('a',1),('b',2);
		INSERT INTO multipart VALUES ('a',1,1),('a',2,2);
		INSERT INTO keyless VALUES(1),(1);
		INSERT INTO generated VALUES ('a',1),('b',2);
		INSERT INTO shadow VALUES(1,'first',1),(2,'second',2);
		INSERT INTO descending VALUES(NULL,1),(NULL,2);
	`, `
		UPDATE raw SET x=11 WHERE x=1;
		UPDATE nulls SET x=11 WHERE x=1;
		UPDATE badtext SET x=11 WHERE x=1;
		UPDATE noid SET x=11 WHERE x=1;
		UPDATE multipart SET x=11 WHERE x=1;
		DELETE FROM keyless WHERE rowid=1;
		UPDATE generated SET x=11 WHERE x=1;
		UPDATE shadow SET x=11 WHERE x=1;
		UPDATE descending SET x=11 WHERE x=1;
	`)
	for _, after := range []string{a, b} {
		left, _ := compareDelta(t, s, a, after)
		for _, table := range left {
			if table.Name != "bookings" && len(table.Rows) != 2 {
				t.Fatalf("expected complete %s rows, got %d", table.Name, len(table.Rows))
			}
		}
	}
}

func TestDumpDeltaRebalancedLeaves(t *testing.T) {
	s, a, b := deltaFixture(t, `
		PRAGMA page_size=1024;
		PRAGMA auto_vacuum=FULL;
		CREATE TABLE events(id INTEGER PRIMARY KEY, label TEXT, body BLOB);
		WITH RECURSIVE nums(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM nums WHERE i<4096)
		INSERT INTO events SELECT i*97%4096, printf('%04d',i*97%4096), zeroblob(80) FROM nums;
	`, `
		DELETE FROM events WHERE id BETWEEN 501 AND 550;
		UPDATE events SET body=zeroblob(430) WHERE id BETWEEN 3021 AND 3030 OR id IN (5,3988);
	`)
	left, right := compareDelta(t, s, a, b)
	for _, table := range []state.Table{left[0], right[0]} {
		if len(table.Rows) == 0 || len(table.Rows) > 1000 {
			t.Fatalf("unexpected row count after rebalancing: %d", len(table.Rows))
		}
		var prev string
		for _, row := range table.Rows {
			label := row["label"].(string)
			if label <= prev {
				t.Fatalf("rowid order lost: %s after %s", label, prev)
			}
			prev = label
		}
	}
}

func TestDumpDeltaOverflowOnly(t *testing.T) {
	s, a, b := deltaFixture(t, `
		CREATE TABLE articles(id VARCHAR(24) PRIMARY KEY, body TEXT);
		WITH RECURSIVE nums(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM nums WHERE i<24)
		INSERT INTO articles SELECT printf('post-%d',i),printf('%012000d',i)||printf('end-of-post-%d.',i) FROM nums;
	`, "")
	path := filepath.Join(b, "app.db")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pos := bytes.Index(data, []byte("end-of-post-7."))
	if pos < 0 {
		t.Fatal("missing marker in overflow page")
	}
	data[pos] = 'E'
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	left, right := compareDelta(t, s, a, b)
	if got := diff.Compute(left, right).Count(); got != 1 || len(left[0].Rows) >= 24 {
		t.Fatalf("got %d changes in %d rows for one overflow-only edit", got, len(left[0].Rows))
	}
}

func TestDumpDeltaMovedRootAndMultipleFiles(t *testing.T) {
	s, a, b := deltaFixture(t, fmt.Sprintf(bookingsSQL, 2000)+`
		CREATE TABLE migrations(id INTEGER PRIMARY KEY, name TEXT);
		INSERT INTO migrations VALUES (1,'first'),(2,'second');
	`, `
		ALTER TABLE migrations RENAME TO old;
		CREATE TABLE migrations(id INTEGER PRIMARY KEY, name TEXT);
		INSERT INTO migrations SELECT * FROM old;
		INSERT INTO migrations VALUES (3,'third');
		DROP TABLE old;
	`)
	for _, dir := range []string{a, b} {
		if err := copyRegularFile(filepath.Join(dir, "app.db"), filepath.Join(dir, "second.db")); err != nil {
			t.Fatal(err)
		}
	}
	s.Databases = append(s.Databases, "second.db")
	left, right := compareDelta(t, s, a, b)
	if len(left) != 4 || left[0].Name != "app.bookings" || len(left[0].Rows) != 0 || left[3].Name != "second.migrations" || len(left[3].Rows) != 2 || len(right[3].Rows) != 3 {
		t.Fatal("moving one table should not disable sparse reads of other tables")
	}
}

func TestDumpDeltaSmallCompanion(t *testing.T) {
	s, a, b := deltaFixture(t, fmt.Sprintf(bookingsSQL, 2000), editBookings)
	for _, dir := range []string{a, b} {
		deltaExec(t, filepath.Join(dir, "aux.db"), "CREATE TABLE log(id TEXT PRIMARY KEY, message TEXT); INSERT INTO log VALUES ('a', 'old')")
	}
	deltaExec(t, filepath.Join(b, "aux.db"), "UPDATE log SET message = 'new'")
	aux := State{Databases: []string{"aux.db"}}
	if _, _, ok := aux.DumpDelta(t.Context(), a, b); ok {
		t.Fatal("expected a full scan of a small standalone database")
	}
	s.Databases = append(s.Databases, "aux.db")
	left, right := compareDelta(t, s, a, b)
	if len(left[0].Rows) >= 2000 || left[1].Name != "aux.log" || len(right[1].Rows) != 1 {
		t.Fatal("expected sparse bookings and the changed auxiliary row")
	}
	if err := os.WriteFile(filepath.Join(b, "aux.db-wal"), []byte("busy"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.DumpDelta(t.Context(), a, b); ok {
		t.Fatal("an auxiliary WAL must still force fallback")
	}
}

func TestDumpDeltaPendingWAL(t *testing.T) {
	s, a, b := deltaFixture(t, "PRAGMA journal_mode=WAL;"+fmt.Sprintf(bookingsSQL, 5000), "")
	path := filepath.Join(b, "app.db")
	db, err := sql.Open("sqlite", sqliteDSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("PRAGMA wal_autocheckpoint=0;" + editBookings); err != nil {
		t.Fatal(err)
	}
	read := func(suffix string) []byte {
		t.Helper()
		data, err := os.ReadFile(path + suffix)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	main, wal, shm := read(""), read("-wal"), read("-shm")
	left, right := compareDelta(t, s, a, b)
	if len(left[0].Rows) >= 5000 || len(right[0].Rows) >= 5000 || diff.Compute(left, right).Count() != 5 {
		t.Fatalf("expected five changes from sparse WAL rows, got %d changes from %d and %d rows",
			diff.Compute(left, right).Count(), len(left[0].Rows), len(right[0].Rows))
	}
	if !bytes.Equal(main, read("")) || !bytes.Equal(wal, read("-wal")) || !bytes.Equal(shm, read("-shm")) {
		t.Fatal("reading the delta modified the original database or its sidecars")
	}
	if _, err := db.Exec("ALTER TABLE bookings ADD COLUMN locale TEXT"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.DumpDelta(t.Context(), a, b); ok {
		t.Fatal("a schema change in the WAL must fall back to a full read")
	}
}

func TestDumpDeltaFallsBack(t *testing.T) {
	s, a, b := deltaFixture(t, "PRAGMA page_size=1024;"+fmt.Sprintf(bookingsSQL, 2000), "")
	reject := func(ctx context.Context, before, after string) {
		t.Helper()
		if left, right, ok := s.DumpDelta(ctx, before, after); ok || left != nil || right != nil {
			t.Fatalf("expected fallback for %q and %q", before, after)
		}
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	reject(canceled, a, b)
	for _, suffix := range []string{"-journal", "-shm", "-wal"} {
		path := filepath.Join(b, "app.db"+suffix)
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		reject(t.Context(), a, b)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	reject(t.Context(), a, t.TempDir())
	t.Run("symlink", func(t *testing.T) {
		c := t.TempDir()
		symlink.Make(t, filepath.Join(b, "app.db"), filepath.Join(c, "app.db"))
		reject(t.Context(), a, c)
	})
	deltaExec(t, filepath.Join(b, "app.db"), "UPDATE bookings SET status='canceled'")
	reject(t.Context(), a, b)
	if err := copyRegularFile(filepath.Join(a, "app.db"), filepath.Join(b, "app.db")); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.DumpDelta(t.Context(), a, b); !ok {
		t.Fatal("freshly restored pair should qualify")
	}
	deltaExec(t, filepath.Join(b, "app.db"), "ALTER TABLE bookings ADD COLUMN locale TEXT DEFAULT 'en'")
	reject(t.Context(), a, b)
}

func TestDumpDeltaRejectsMalformedOrLegacyLayout(t *testing.T) {
	s, a, b := deltaFixture(t, "PRAGMA page_size=512;"+fmt.Sprintf(bookingsSQL, 2000), "")
	path := filepath.Join(b, "app.db")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if data[512] != tableInterior {
		t.Fatal("fixture should have an interior root")
	}
	for _, tc := range []struct {
		name   string
		offset int
		value  []byte
	}{
		{"page size", 16, []byte{0, 0}},
		{"read format", 19, []byte{3}},
		{"reserved", 20, []byte{1}},
		{"schema version", 47, []byte{3}},
		{"text encoding", 59, []byte{2}},
		{"cycle", 512 + 8, []byte{0, 0, 0, 2}},
		{"cell pointer", 512 + 12, []byte{0xff, 0xff}},
	} {
		broken := bytes.Clone(data)
		copy(broken[tc.offset:], tc.value)
		if err := os.WriteFile(path, broken, 0600); err != nil {
			t.Fatal(err)
		}
		if _, _, ok := s.DumpDelta(t.Context(), a, b); ok {
			t.Errorf("accepted unsupported %s", tc.name)
		}
	}
}

func TestDeltaMalformedLeaf(t *testing.T) {
	for _, cell := range [][]byte{
		{0x80},
		{3, 0xff},
		bytes.Repeat([]byte{0xff}, 9),
		{2, 1, 0x80, 0x80},
		{2, 1, 2, 0x80},
		{2, 1, 2, 15},
		{3, 1, 2, 15, 0xff},
		{0x84, 0, 1},
	} {
		page := make([]byte, 512)
		page[0], page[4] = tableLeaf, 1
		binary.BigEndian.PutUint16(page[8:], uint16(len(page)-len(cell)))
		copy(page[len(page)-len(cell):], cell)
		if _, ok := leafSpan(page, true); ok {
			t.Errorf("accepted invalid cell %x", cell)
		}
	}
}

func FuzzDeltaLeaf(f *testing.F) {
	f.Add([]byte{3, 1, 2, 15, 'a'})
	f.Add([]byte{0x80})
	f.Add(bytes.Repeat([]byte{0xff}, 9))
	f.Fuzz(func(t *testing.T, cell []byte) {
		if len(cell) > 65526 {
			return
		}
		page := make([]byte, max(512, len(cell)+10))
		page[0], page[4] = tableLeaf, 1
		binary.BigEndian.PutUint16(page[8:], uint16(len(page)-len(cell)))
		copy(page[len(page)-len(cell):], cell)
		span, ok := leafSpan(page, true)
		if ok && (span.count != 1 || span.first != span.last) {
			t.Fatal("inconsistent single-row span")
		}
	})
}

func BenchmarkDumpDelta(b *testing.B) {
	s, a, f := deltaFixture(b, fmt.Sprintf(bookingsSQL, 100000), editBookings)
	for _, sparse := range []bool{false, true} {
		name := "full"
		if sparse {
			name = "delta"
		}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			ctx := b.Context()
			for b.Loop() {
				var left, right []state.Table
				if sparse {
					var ok bool
					left, right, ok = s.DumpDelta(ctx, a, f)
					if !ok || len(left[0].Rows) >= 1000 {
						b.Fatal("no sparse delta")
					}
				} else {
					var err error
					left, err = s.DumpReadOnly(ctx, a, io.Discard)
					if err != nil {
						b.Fatal(err)
					}
					right, err = s.DumpReadOnly(ctx, f, io.Discard)
					if err != nil {
						b.Fatal(err)
					}
				}
				if got := diff.Compute(left, right).Count(); got != 5 {
					b.Fatalf("got %d changes", got)
				}
			}
		})
	}
}

func TestDumpDeltaDeclinesShadowedTableInfo(t *testing.T) {
	s, before, after := deltaFixture(t, `
		CREATE TABLE records(id INTEGER PRIMARY KEY, body BLOB);
		INSERT INTO records VALUES(1, zeroblob(140000));
	`, "CREATE VIEW Pragma_Table_Info AS SELECT 1 AS id")
	if _, err := s.DumpReadOnly(t.Context(), after, io.Discard); err == nil {
		t.Fatal("expected the view to shadow the full reader's table-info query")
	}
	for _, pair := range [][2]string{{before, after}, {after, before}} {
		if _, _, ok := s.DumpDelta(t.Context(), pair[0], pair[1]); ok {
			t.Fatal("sparse reads must not suppress the full reader's schema error")
		}
	}
}

type fileSnapshot struct {
	data    []byte
	modTime time.Time
}

func captureFiles(t *testing.T, paths ...string) map[string]fileSnapshot {
	t.Helper()
	out := make(map[string]fileSnapshot, len(paths))
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		out[p] = fileSnapshot{data: data, modTime: info.ModTime()}
	}
	return out
}

func assertFilesUntouched(t *testing.T, before map[string]fileSnapshot) {
	t.Helper()
	for p, want := range before {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("%s disappeared or failed stat: %v", p, err)
		}
		if !info.ModTime().Equal(want.modTime) {
			t.Fatalf("%s mtime changed: %v -> %v", p, want.modTime, info.ModTime())
		}
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want.data) {
			t.Fatalf("%s contents were modified", p)
		}
	}
}

func TestDumpDeltaMultiDBPendingWAL(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	primarySQL := "PRAGMA journal_mode=WAL;" + fmt.Sprintf(bookingsSQL, 3000)
	auxSQL := `
		PRAGMA journal_mode=WAL;
		CREATE TABLE logs(id TEXT PRIMARY KEY, message TEXT);
		WITH RECURSIVE nums(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM nums WHERE i<=1000)
		INSERT INTO logs SELECT printf('log_%06d',i), printf('entry-%d',i) FROM nums;`
	deltaExec(t, filepath.Join(a, "data.db"), primarySQL)
	deltaExec(t, filepath.Join(a, "auxiliary.db"), auxSQL)
	for _, name := range []string{"data.db", "auxiliary.db"} {
		if err := copyRegularFile(filepath.Join(a, name), filepath.Join(b, name)); err != nil {
			t.Fatal(err)
		}
	}
	s := State{Databases: []string{"data.db", "auxiliary.db"}}

	dataPath := filepath.Join(b, "data.db")
	dataDB, err := sql.Open("sqlite", sqliteDSN(dataPath, false))
	if err != nil {
		t.Fatal(err)
	}
	defer dataDB.Close()
	if _, err := dataDB.Exec("PRAGMA wal_autocheckpoint=0;" + editBookings); err != nil {
		t.Fatal(err)
	}
	auxPath := filepath.Join(b, "auxiliary.db")
	snap1 := captureFiles(t, dataPath, dataPath+"-wal", dataPath+"-shm", auxPath)
	left, right := compareDelta(t, s, a, b)
	if len(left) != 2 || left[0].Name != "data.bookings" || left[1].Name != "auxiliary.logs" {
		t.Fatalf("unexpected tables: %+v", left)
	}
	if len(left[0].Rows) >= 3000 || len(left[1].Rows) != 0 {
		t.Fatalf("expected sparse data.bookings and 0 unchanged auxiliary.logs rows, got %d and %d", len(left[0].Rows), len(left[1].Rows))
	}
	if got := diff.Compute(left, right).Count(); got != 5 {
		t.Fatalf("expected 5 changes, got %d", got)
	}
	assertFilesUntouched(t, snap1)

	auxDB, err := sql.Open("sqlite", sqliteDSN(auxPath, false))
	if err != nil {
		t.Fatal(err)
	}
	defer auxDB.Close()
	if _, err := auxDB.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(auxPath + "-wal"); err != nil || info.Size() != 0 {
		t.Fatalf("expected 0-byte auxiliary.db-wal, got info=%v err=%v", info, err)
	}
	if _, err := os.Stat(auxPath + "-shm"); err != nil {
		t.Fatalf("expected auxiliary.db-shm to exist: %v", err)
	}
	snap2 := captureFiles(t, dataPath, dataPath+"-wal", dataPath+"-shm", auxPath, auxPath+"-wal", auxPath+"-shm")
	if _, _, ok := s.DumpDelta(t.Context(), a, b); ok {
		t.Fatal("expected fallback with an open auxiliary database and a 0-byte WAL")
	}
	assertFilesUntouched(t, snap2)

	if _, err := auxDB.Exec("PRAGMA wal_autocheckpoint=0; UPDATE logs SET message='updated' WHERE id='log_000042'; INSERT INTO logs VALUES('log_new','hello');"); err != nil {
		t.Fatal(err)
	}
	snap3 := captureFiles(t, dataPath, dataPath+"-wal", dataPath+"-shm", auxPath, auxPath+"-wal", auxPath+"-shm")
	left, right = compareDelta(t, s, a, b)
	if len(left[0].Rows) >= 3000 || len(left[1].Rows) >= 1000 {
		t.Fatalf("expected sparse reads for both DBs, got %d and %d rows", len(left[0].Rows), len(left[1].Rows))
	}
	if got := diff.Compute(left, right).Count(); got != 7 {
		t.Fatalf("expected 7 changes across both DBs, got %d", got)
	}
	assertFilesUntouched(t, snap3)
}

func TestDumpDeltaZeroByteAndHeaderOnlyWAL(t *testing.T) {
	s, a, b := deltaFixture(t, "PRAGMA journal_mode=WAL;"+fmt.Sprintf(bookingsSQL, 3000), "")
	path := filepath.Join(b, "app.db")

	db, err := sql.Open("sqlite", sqliteDSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA wal_autocheckpoint=0;" + editBookings + "PRAGMA wal_checkpoint(TRUNCATE);"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if info, err := os.Stat(path + "-wal"); err != nil || info.Size() != 0 {
		db.Close()
		t.Fatalf("expected 0-byte -wal, got %v %v", info, err)
	}
	if _, err := os.Stat(path + "-shm"); err != nil {
		db.Close()
		t.Fatalf("expected -shm to exist: %v", err)
	}
	snap := captureFiles(t, path, path+"-wal", path+"-shm")
	if _, _, ok := s.DumpDelta(t.Context(), a, b); ok {
		db.Close()
		t.Fatal("expected fallback with a live WAL connection after a truncate checkpoint")
	}
	assertFilesUntouched(t, snap)

	if _, err := db.Exec("UPDATE bookings SET status='held' WHERE id='booking_00000111'"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	walData, err := os.ReadFile(path + "-wal")
	if err != nil || len(walData) < walHeaderSize {
		db.Close()
		t.Fatalf("failed reading WAL header: len=%d err=%v", len(walData), err)
	}
	walHdr := bytes.Clone(walData[:walHeaderSize])
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path+"-wal", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	snapNoSHM := captureFiles(t, path, path+"-wal")
	left, right := compareDelta(t, s, a, b)
	if len(left[0].Rows) >= 3000 || diff.Compute(left, right).Count() != 6 {
		t.Fatalf("expected sparse read with 6 changes for 0-byte WAL without shm, got %d", diff.Compute(left, right).Count())
	}
	assertFilesUntouched(t, snapNoSHM)

	if err := os.WriteFile(path+"-wal", walHdr, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+"-shm", make([]byte, 32768), 0o600); err != nil {
		t.Fatal(err)
	}
	snapWithSHM := captureFiles(t, path, path+"-wal", path+"-shm")
	if _, _, ok := s.DumpDelta(t.Context(), a, b); ok {
		t.Fatal("expected fallback with a header-only WAL and shared memory")
	}
	assertFilesUntouched(t, snapWithSHM)
	if err := os.Remove(path + "-shm"); err != nil {
		t.Fatal(err)
	}
	snapHdr := captureFiles(t, path, path+"-wal")
	left, right = compareDelta(t, s, a, b)
	if diff.Compute(left, right).Count() != 6 {
		t.Fatalf("expected 6 changes for 32-byte header-only WAL, got %d", diff.Compute(left, right).Count())
	}
	assertFilesUntouched(t, snapHdr)
}

func TestDumpDeltaWALAndJournalFallbacks(t *testing.T) {
	s, a, b := deltaFixture(t, "PRAGMA journal_mode=WAL;"+fmt.Sprintf(bookingsSQL, 3000), "")
	path := filepath.Join(b, "app.db")
	db, err := sql.Open("sqlite", sqliteDSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA wal_autocheckpoint=0;" + editBookings); err != nil {
		db.Close()
		t.Fatal(err)
	}
	validWAL, err := os.ReadFile(path + "-wal")
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	if err := copyRegularFile(filepath.Join(a, "app.db"), path); err != nil {
		t.Fatal(err)
	}

	cleanSidecars := func() {
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			_ = os.Remove(path + suffix)
		}
	}

	t.Run("active-journal", func(t *testing.T) {
		defer cleanSidecars()
		journal := append(bytes.Clone(sqliteJournalMagic[:]), make([]byte, 512)...)
		if err := os.WriteFile(path+"-journal", journal, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, ok := s.DumpDelta(t.Context(), a, b); ok {
			t.Fatal("non-empty rollback journal must fall back")
		}
	})

	corruptHeader := bytes.Clone(validWAL[:walHeaderSize])
	corruptHeader[31] ^= 0xff
	wrongPageSize := bytes.Clone(validWAL[:walHeaderSize])
	binary.BigEndian.PutUint32(wrongPageSize[8:12], 512)
	s0, s1 := walChecksum(wrongPageSize[:24], binary.BigEndian.Uint32(wrongPageSize[0:4]) == walMagicBE)
	binary.BigEndian.PutUint32(wrongPageSize[24:28], s0)
	binary.BigEndian.PutUint32(wrongPageSize[28:32], s1)
	corruptFrame := bytes.Clone(validWAL)
	for i := walHeaderSize + 16; i < len(corruptFrame); i++ {
		corruptFrame[i] ^= 0xff
	}

	cases := []struct {
		name string
		wal  []byte
	}{
		{"too-short", []byte("busy")},
		{"bad-magic-32", bytes.Repeat([]byte{'X'}, walHeaderSize)},
		{"bad-checksum-32", corruptHeader},
		{"wrong-page-size-32", wrongPageSize},
		{"truncated-frame", validWAL[:walHeaderSize+64]},
		{"corrupt-frame", corruptFrame},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer cleanSidecars()
			if err := os.WriteFile(path+"-wal", tc.wal, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path+"-shm", make([]byte, 32768), 0o600); err != nil {
				t.Fatal(err)
			}
			snap := captureFiles(t, path, path+"-wal", path+"-shm")
			if _, _, ok := s.DumpDelta(t.Context(), a, b); ok {
				t.Fatalf("corrupt/truncated WAL %q must fall back", tc.name)
			}
			assertFilesUntouched(t, snap)
		})
	}
}
