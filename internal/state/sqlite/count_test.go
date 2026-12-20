package sqlite

import (
	"context"
	"encoding/binary"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotRowsMatchDump(t *testing.T) {
	r := &running{dir: t.TempDir(), databases: []string{"large.db"}}
	path := filepath.Join(r.dir, r.databases[0])
	deltaExec(t, path, fmt.Sprintf(bookingsSQL, 2500)+`
		CREATE TABLE "order""date" (id INTEGER PRIMARY KEY, data TEXT);
		INSERT INTO "order""date" VALUES(1, NULL);
		CREATE TABLE "empty" (a TEXT PRIMARY KEY) WITHOUT ROWID;
		CREATE VIEW stats AS SELECT count(*) FROM bookings;`)
	got := r.SnapshotRows(t.Context(), 64<<10)
	full, err := r.Dump(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{}
	for _, table := range full {
		want[table.Name] = len(table.Rows)
	}
	if !maps.Equal(got, want) || len(got) != 3 {
		t.Fatalf("counted rows %v vs dumped %v", got, want)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if r.SnapshotRows(ctx, 1) != nil {
		t.Fatal("ignored cancellation")
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if err := os.WriteFile(path+suffix, []byte("pending"), 0600); err != nil {
			t.Fatal(err)
		}
		if r.SnapshotRows(t.Context(), 1) != nil {
			t.Fatalf("ignored %s sidecar", suffix)
		}
		if err := os.Remove(path + suffix); err != nil {
			t.Fatal(err)
		}
	}
	deltaExec(t, path, "CREATE TABLE generated(x INTEGER, doubled INTEGER AS (x*2));")
	if r.SnapshotRows(t.Context(), 1) != nil {
		t.Fatal("counted generated columns without evaluating them")
	}
	deltaExec(t, path, "DROP TABLE generated; CREATE TABLE pragma_table_info(x);")
	if r.SnapshotRows(t.Context(), 1) != nil {
		t.Fatal("ignored shadowed primary-key query")
	}
	deltaExec(t, path, "DROP TABLE pragma_table_info; CREATE VIRTUAL TABLE search USING fts5(body);")
	if r.SnapshotRows(t.Context(), 1) != nil {
		t.Fatal("counted virtual table")
	}
}

func TestSnapshotRowsDeclineCorruptRecord(t *testing.T) {
	r := &running{dir: t.TempDir(), databases: []string{"corrupt.db"}}
	path := filepath.Join(r.dir, r.databases[0])
	deltaExec(t, path, `PRAGMA page_size = 4096; PRAGMA auto_vacuum = NONE;
		CREATE TABLE damaged(a TEXT); INSERT INTO damaged VALUES ('text');
		CREATE TABLE padding(b BLOB); INSERT INTO padding VALUES (zeroblob(180000));`)
	if r.SnapshotRows(t.Context(), 1) == nil {
		t.Fatal("declined valid database")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	page := data[4096:8192]
	cell := int(binary.BigEndian.Uint16(page[8:]))
	if page[0] != tableLeaf || cell+2 >= len(page) {
		t.Fatalf("unexpected table leaf at page 2: type %#x, cell %d", page[0], cell)
	}
	page[cell+2] = 0x7f
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if r.SnapshotRows(t.Context(), 1) != nil {
		t.Fatal("accepted invalid record header")
	}
	if _, err := r.Dump(t.Context()); err == nil {
		t.Fatal("expected full read to report corruption")
	}
}

func BenchmarkSnapshotRows(b *testing.B) {
	r := &running{dir: b.TempDir(), databases: []string{"booking.db"}}
	const count = 100000
	deltaExec(b, filepath.Join(r.dir, r.databases[0]), fmt.Sprintf(bookingsSQL, count))
	b.Run("dump", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			tables, err := r.Dump(b.Context())
			if err != nil || len(tables) != 1 || len(tables[0].Rows) != count {
				b.Fatalf("invalid snapshot dump: %v", err)
			}
		}
	})
	b.Run("count", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			rows := r.SnapshotRows(b.Context(), 4<<20)
			if len(rows) != 1 || rows["bookings"] != count {
				b.Fatalf("invalid snapshot counts: %v", rows)
			}
		}
	})
}
