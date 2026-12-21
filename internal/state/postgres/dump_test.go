package postgres

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/LynnfiniteOrg/doppel/internal/testutil/pgslot"
)

func newDumpConn(t testing.TB) *pgx.Conn {
	t.Helper()
	if _, err := BinDir(); err != nil {
		t.Skip(err)
	}
	pgslot.Acquire(t)
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s := State{Database: "app"}
	if err := s.Init(ctx, dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	r, err := s.Start(ctx, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Stop(); err != nil {
			t.Error(err)
		}
	})
	c, err := pgx.Connect(ctx, r.Env()["DOPPEL_DATABASE_URL"])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(ctx) })
	return c
}

func TestDumpScalarColumns(t *testing.T) {
	conn := newDumpConn(t)
	ctx := context.Background()
	if _, err := conn.Exec(ctx, `
		CREATE TABLE scalars (
			"small" smallint, id int, dropped text, amount bigint, confirmed boolean,
			"some name" varchar(40), "notes""body" text
		);
		ALTER TABLE scalars DROP COLUMN dropped;
		INSERT INTO scalars VALUES
			(-32768, -2147483648, -9223372036854775808, false, 'λ', E'quote " and newline\n'),
			(32767, 2147483647, 9223372036854775807, true, '', repeat('a', 70000)),
			(NULL, NULL, NULL, NULL, NULL, NULL),
			(1, 1, 1, true, '', repeat('a', 70000)),
			(2, 2, 2, true, '', repeat('b', 70000));
		SET DateStyle = 'SQL, DMY';
		SET TIME ZONE 'America/New_York';
		CREATE TABLE formatted (
			"when" timestamp, created_at timestamptz, birthday date, uid uuid,
			amount numeric, score real, weight double precision
		);
		INSERT INTO formatted VALUES
			('2026-01-03 01:23:45.600', '2026-07-01 07:08:09.123456+00', '2000-02-29',
			 '81c4b477-8c05-401b-b85d-29e7a4b195ac', 12345678901234567890.0100, -1e-20, 1e290),
			('-infinity', 'infinity', 'infinity', NULL, 'NaN', 'Infinity', '-Infinity'),
			('0250-02-21 13:00 BC', '0250-02-21 13:00+00 BC', '0250-02-21 BC',
			 NULL, 0.00, '-0', 'NaN'),
			(NULL, NULL, NULL, NULL, NULL, NULL, NULL);
		CREATE TABLE structured (amount numeric, info jsonb);
		INSERT INTO structured VALUES (0.010, '{"items":[true, null, 4]}');
		CREATE TABLE empty (id int);
		CREATE TABLE no_columns ();
		INSERT INTO no_columns DEFAULT VALUES;
	`); err != nil {
		t.Fatal(err)
	}
	checkDumpAgainstJSON(t, conn)
	cfg := conn.Config()
	cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
	textConn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer textConn.Close(ctx)
	checkDumpAgainstJSON(t, textConn)
	rows, err := conn.Query(ctx, `SELECT '{}'::json AS changed`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readDirectRows(rows, []string{"changed"}, []uint32{pgtype.TextOID}); err == nil {
		t.Fatal("expected an error when a text column changes to JSON during the dump")
	}
}

func TestDumpManyChunksKeepsOrderAndValues(t *testing.T) {
	conn := newDumpConn(t)
	ctx := context.Background()
	if _, err := conn.Exec(ctx, `
		CREATE TABLE a_many (id int PRIMARY KEY, status text, amount bigint, flag boolean, at timestamptz, note text);
		INSERT INTO a_many SELECT id,
			CASE WHEN id % 7 = 0 THEN NULL ELSE 'state-' || (id % 3) END,
			CASE WHEN id % 11 = 0 THEN NULL ELSE id::bigint * 1000003 - 4000000000 END,
			id % 2 = 0,
			timestamptz '2026-01-01 00:00+00' + id * interval '37 seconds',
			CASE WHEN id % 997 = 0 THEN repeat('long-' || id, 30000) WHEN id % 5 = 0 THEN '' ELSE 'note ' || id END
		FROM generate_series(1, 7000) id;
		CREATE TABLE b_empty (id int);
		CREATE TABLE c_one (id int, label text);
		INSERT INTO c_one VALUES (1, 'only');
		CREATE TABLE d_large AS SELECT id, md5(id::text) AS digest FROM generate_series(1, 3100) id;
		CREATE TABLE e_order AS SELECT 3100 - id AS id, (id * 7919) % 101 AS bucket FROM generate_series(0, 3100) id;
	`); err != nil {
		t.Fatal(err)
	}
	checkDumpAgainstJSON(t, conn)
	tables, err := dumpConn(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, table := range tables {
		counts[table.Name] = len(table.Rows)
		if table.Rows == nil {
			t.Errorf("%s: rows are nil", table.Name)
		}
	}
	if want := map[string]int{"a_many": 7000, "b_empty": 0, "c_one": 1, "d_large": 3100, "e_order": 3101}; !reflect.DeepEqual(counts, want) {
		t.Fatalf("row counts %v, want %v", counts, want)
	}
}

func checkDumpAgainstJSON(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	ctx := context.Background()
	for _, readOnly := range []bool{false, true} {
		tables, err := dumpConnMode(ctx, conn, readOnly)
		if err != nil {
			t.Fatal(err)
		}
		if want := countUserTables(t, conn); len(tables) != want {
			t.Fatalf("expected %d tables, got %d", want, len(tables))
		}
		for _, table := range tables {
			rows, err := conn.Query(ctx, "SELECT pg_catalog.row_to_json(t)::pg_catalog.text FROM "+pgx.Identifier{table.Name}.Sanitize()+" t")
			if err != nil {
				t.Fatal(err)
			}
			want, err := readDumpRows(rows)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(table.Rows, want) {
				t.Errorf("readOnly=%v: %s differs from row_to_json", readOnly, table.Name)
			}
		}
	}
}

func countUserTables(t *testing.T, conn *pgx.Conn) int {
	t.Helper()
	var n int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'p') AND n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg_toast%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func BenchmarkDumpPostgres(b *testing.B) {
	conn := newDumpConn(b)
	ctx := context.Background()
	for _, size := range []int{128, 4096} {
		b.Run(fmt.Sprintf("notes_%d", size), func(b *testing.B) {
			if _, err := conn.Exec(ctx, `CREATE TABLE bookings AS SELECT
				id, id % 100 AS seat, 'user' || id AS customer, id % 17 = 0 AS cancelled,
				repeat('x', $1) AS notes
				FROM generate_series(1, 20000) id`, size); err != nil {
				b.Fatal(err)
			}
			defer conn.Exec(ctx, "DROP TABLE bookings")
			benchmarkDump(b, conn)
		})
	}
	b.Run("articles", func(b *testing.B) {
		if _, err := conn.Exec(ctx, `CREATE TABLE articles AS SELECT
			id, 'Article ' || id AS title, 'user' || (id % 40) AS author,
			repeat('Excerpt for article ' || id || ' ', 24) AS body,
			timestamp '2026-01-01' + id * interval '1 minute' AS created_at,
			timestamptz '2026-02-01 12:00+00' + id * interval '1 minute' AS updated_at
			FROM generate_series(1, 20000) id`); err != nil {
			b.Fatal(err)
		}
		defer conn.Exec(ctx, "DROP TABLE articles")
		benchmarkDump(b, conn)
	})
}

func benchmarkDump(b *testing.B, conn *pgx.Conn) {
	b.Helper()
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		tables, err := dumpConn(ctx, conn)
		if err != nil {
			b.Fatal(err)
		}
		if len(tables) != 1 || len(tables[0].Rows) != 20000 {
			b.Fatal("incomplete dump")
		}
	}
}
