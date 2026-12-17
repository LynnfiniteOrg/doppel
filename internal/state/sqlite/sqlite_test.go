package sqlite

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/state"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func TestDumpReadOnlyLeavesDirUntouched(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state #1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "app.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE items (id TEXT PRIMARY KEY, n INTEGER, f REAL, raw BLOB, note TEXT)`,
		`INSERT INTO items VALUES ('a', 42, 1.5, X'00ff', NULL)`,
		`INSERT INTO items VALUES ('b', 0, -2.25, X'6869', 'hello')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(stmt, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeEntries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	s := State{Databases: []string{"app.db"}}
	got, err := state.DumpCopy(ctx, s, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	want, err := state.DumpCloned(ctx, s, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DumpReadOnly = %+v, DumpCloned = %+v", got, want)
	}
	afterInfo, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	afterEntries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !afterInfo.ModTime().Equal(beforeInfo.ModTime()) || afterInfo.Size() != beforeInfo.Size() || len(afterEntries) != len(beforeEntries) {
		t.Fatalf("DumpReadOnly modified state dir: entries %d -> %d, mtime %v -> %v", len(beforeEntries), len(afterEntries), beforeInfo.ModTime(), afterInfo.ModTime())
	}
}

func TestDumpReadOnlyFallsBackWithWAL(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "app.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT); INSERT INTO t VALUES (1, 'from-wal');`); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if canReadDirectly(dir, []string{"app.db"}) {
		t.Fatal("WAL sidecar must disable direct immutable read")
	}
	s := State{Databases: []string{"app.db"}}
	tables, err := state.DumpCopy(ctx, s, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) != 1 || len(tables[0].Rows) != 1 || tables[0].Rows[0]["v"] != "from-wal" {
		t.Fatalf("WAL fallback missed row: %+v", tables)
	}
}

func TestDumpReadOnlyRejectsSymlink(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	outside := filepath.Join(root, "outside.db")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "state")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "app.db")
	symlink.Make(t, outside, linkPath)
	db, err := sql.Open("sqlite", linkPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT); INSERT INTO t VALUES (1, 'from-linked-wal');`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	defer db.Close()
	beforeInfo, err := os.Stat(outside)
	if err != nil {
		t.Fatal(err)
	}
	if canReadDirectly(dir, []string{"app.db"}) {
		t.Fatal("symlink database must disable direct immutable read")
	}
	s := State{Databases: []string{"app.db"}}
	tables, err := state.DumpCopy(ctx, s, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	want, err := state.DumpCloned(ctx, s, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tables, want) {
		t.Fatalf("symlink WAL fallback differed from clone:\nDumpCopy=  %#v\nDumpCloned=%#v", tables, want)
	}
	if len(tables) != 1 || len(tables[0].Rows) != 1 || tables[0].Rows[0]["v"] != "from-linked-wal" {
		t.Fatalf("symlink WAL fallback missed row: %+v", tables)
	}
	afterInfo, err := os.Stat(outside)
	if err != nil {
		t.Fatal(err)
	}
	if !afterInfo.ModTime().Equal(beforeInfo.ModTime()) || afterInfo.Size() != beforeInfo.Size() {
		t.Fatalf("symlink fallback touched original target: size %d -> %d, mtime %v -> %v", beforeInfo.Size(), afterInfo.Size(), beforeInfo.ModTime(), afterInfo.ModTime())
	}
}

func TestSQLiteDSNPreservesUNC(t *testing.T) {
	dsn := sqliteDSN(`\\server\share\state #1\app.db`, false)
	if strings.HasPrefix(dsn, "file://") {
		t.Fatalf("UNC path must not become a URI authority: %s", dsn)
	}
	if !strings.Contains(dsn, "%231") {
		t.Fatalf("UNC path must still escape # in DSN: %s", dsn)
	}
	if canReadDirectly(`\\server\share\state`, []string{"app.db"}) {
		t.Fatal("UNC path must disable direct immutable read")
	}
}

func TestDumpReadOnlyMissingDir(t *testing.T) {
	s := State{Databases: []string{"app.db"}}
	_, err := state.DumpCopy(context.Background(), s, filepath.Join(t.TempDir(), "missing"), io.Discard)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("want os.ErrNotExist, got %v", err)
	}
}

func TestDumpReadOnlySkipsNonRegularSidecar(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "app.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT); INSERT INTO t VALUES (1, 'ok');`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dbPath+"-wal", 0o755); err != nil {
		t.Fatal(err)
	}
	s := State{Databases: []string{"app.db"}}
	tables, err := state.DumpCopy(ctx, s, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) != 1 || len(tables[0].Rows) != 1 || tables[0].Rows[0]["v"] != "ok" {
		t.Fatalf("unexpected tables: %+v", tables)
	}
}

func TestDumpReadOnlyMatchesCloneForSymlinkChain(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	outside := filepath.Join(root, "outside.db")
	db, err := sql.Open("sqlite", outside)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT); INSERT INTO t VALUES (1, 'via-chain');`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "state")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	symlink.Make(t, outside, filepath.Join(dir, "abs.db"))
	symlink.Make(t, filepath.Join("..", "abs.db"), filepath.Join(dir, "sub", "app.db"))

	s := State{Databases: []string{filepath.Join("sub", "app.db")}}
	got, err := state.DumpCopy(ctx, s, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	want, err := state.DumpCloned(ctx, s, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DumpCopy = %+v, DumpCloned = %+v", got, want)
	}
	if len(got) != 1 || len(got[0].Rows) != 1 || got[0].Rows[0]["v"] != "via-chain" {
		t.Fatalf("symlink chain missed row: %+v", got)
	}

	extSub := filepath.Join(root, "ext", "sub")
	if err := os.MkdirAll(extSub, 0o755); err != nil {
		t.Fatal(err)
	}
	extDB := filepath.Join(root, "ext", "secret.db")
	db2, err := sql.Open("sqlite", extDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db2.Exec(`CREATE TABLE s (id INTEGER PRIMARY KEY); INSERT INTO s VALUES (1);`); err != nil {
		t.Fatal(err)
	}
	if err := db2.Close(); err != nil {
		t.Fatal(err)
	}
	dir2 := filepath.Join(root, "state2")
	if err := os.MkdirAll(dir2, 0o755); err != nil {
		t.Fatal(err)
	}
	symlink.Make(t, filepath.Join("..", "ext", "sub"), filepath.Join(dir2, "hop"))
	symlink.Make(t, filepath.Join("hop", "..", "secret.db"), filepath.Join(dir2, "app.db"))
	s2 := State{Databases: []string{"app.db"}}
	got2, err := state.DumpCopy(ctx, s2, dir2, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	want2, err := state.DumpCloned(ctx, s2, dir2, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got2, want2) || len(got2) != 0 {
		t.Fatalf("escaping hop+dotdot: DumpCopy=%+v DumpCloned=%+v, want empty", got2, want2)
	}
}

func TestDumpReadOnlyMatchesCloneForRelativeSymlinkWAL(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realDB := filepath.Join(dataDir, "real.db")
	linkDB := filepath.Join(dir, "app.db")
	initDB, err := sql.Open("sqlite", realDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := initDB.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT); INSERT INTO items VALUES (1, 'base')`); err != nil {
		initDB.Close()
		t.Fatal(err)
	}
	if err := initDB.Close(); err != nil {
		t.Fatal(err)
	}
	symlink.Make(t, filepath.Join("data", "real.db"), linkDB)

	writer, err := sql.Open("sqlite", linkDB)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.Exec(`PRAGMA wal_autocheckpoint=0; INSERT INTO items VALUES (2, 'from-wal')`); err != nil {
		t.Fatal(err)
	}
	reader, err := sql.Open("sqlite", linkDB)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	tx, err := reader.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("expected 2 rows in active WAL view, got count=%d err=%v", count, err)
	}

	ctx := context.Background()
	s := State{Databases: []string{"app.db"}}
	got, err := state.DumpCopy(ctx, s, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	want, err := state.DumpCloned(ctx, s, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("relative symlink WAL parity mismatch:\nDumpCopy=  %#v\nDumpCloned=%#v", got, want)
	}
	if len(got) != 1 || len(got[0].Rows) != 2 {
		t.Fatalf("expected both base and uncheckpointed WAL rows, got %#v", got)
	}
}

func TestSplitPathComponentsPlatformSeparators(t *testing.T) {
	got := splitPathComponents(`a\b/c`)
	if filepath.Separator == '\\' {
		want := []string{"a", "b", "c"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("windows split = %v, want %v", got, want)
		}
		if !isRootedPath(`\foo`) {
			t.Fatal("leading backslash should be rooted on Windows")
		}
	} else {
		want := []string{`a\b`, "c"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("unix split = %v, want %v", got, want)
		}
		if isRootedPath(`\foo`) {
			t.Fatal("leading backslash is a filename character on Unix, not rooted")
		}
	}
}

func TestCheckPredicate(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := State{Databases: []string{"app.db", "extra.db"}}
	r, err := s.Start(ctx, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Stop() })
	checker := r.(state.PredicateChecker)

	ok, err := checker.CheckPredicate(ctx, "SELECT 1", "")
	if err != nil || ok {
		t.Fatalf("missing DB file must return false without error: ok=%v err=%v", ok, err)
	}

	appDB, err := sql.Open("sqlite", filepath.Join(dir, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer appDB.Close()
	if _, err := appDB.Exec(`PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE jobs (id INTEGER PRIMARY KEY, status TEXT, done INTEGER);`); err != nil {
		t.Fatal(err)
	}
	extraDB, err := sql.Open("sqlite", filepath.Join(dir, "extra.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer extraDB.Close()
	if _, err := extraDB.Exec(`CREATE TABLE flags (ready INTEGER); INSERT INTO flags VALUES (1);`); err != nil {
		t.Fatal(err)
	}

	if ok, err := checker.CheckPredicate(ctx, "SELECT COUNT(*) FROM jobs WHERE done = 1", ""); err != nil || ok {
		t.Fatalf("expected false before insert: ok=%v err=%v", ok, err)
	}
	if ok, err := checker.CheckPredicate(ctx, "SELECT id, status FROM jobs", ""); err != nil || ok {
		t.Fatalf("expected false for empty multi-col query: ok=%v err=%v", ok, err)
	}
	if _, err := appDB.Exec(`INSERT INTO jobs VALUES (1, 'queued', 0)`); err != nil {
		t.Fatal(err)
	}
	if ok, err := checker.CheckPredicate(ctx, "SELECT done FROM jobs WHERE id = 1", ""); err != nil || ok {
		t.Fatalf("expected false for done=0: ok=%v err=%v", ok, err)
	}
	if ok, err := checker.CheckPredicate(ctx, "SELECT id, status FROM jobs WHERE id = 1", ""); err != nil || !ok {
		t.Fatalf("expected true for non-empty multi-col query: ok=%v err=%v", ok, err)
	}
	if _, err := appDB.Exec(`UPDATE jobs SET status = 'sent', done = 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if ok, err := checker.CheckPredicate(ctx, "SELECT COUNT(*) FROM jobs WHERE done = 1", ""); err != nil || !ok {
		t.Fatalf("expected true reading live WAL update: ok=%v err=%v", ok, err)
	}
	if ok, err := checker.CheckPredicate(ctx, "SELECT ready FROM flags", "extra"); err != nil || !ok {
		t.Fatalf("expected true for extra DB without extension: ok=%v err=%v", ok, err)
	}
	if ok, err := checker.CheckPredicate(ctx, "SELECT ready FROM flags", "extra.db"); err != nil || !ok {
		t.Fatalf("expected true for extra DB with extension: ok=%v err=%v", ok, err)
	}

	for _, bad := range []struct {
		q, db string
	}{
		{"DELETE FROM jobs", ""},
		{"SELECT 0 /* ' */; SELECT 1", ""},
		{"SELECT 0 /* /* */; SELECT 1 -- */", ""},
		{"SELECT 0 /* /* */ ; PRAGMA query_only=0; -- */", ""},
		{"SELECT $x$; SELECT 1; -- $x$", ""},
		{"SELECT * FROM missing_table", ""},
		{"SELECT 1", "nope"},
	} {
		if _, err := checker.CheckPredicate(ctx, bad.q, bad.db); !errors.Is(err, state.ErrInvalidPredicate) {
			t.Errorf("CheckPredicate(%q, %q) = %v, want ErrInvalidPredicate", bad.q, bad.db, err)
		}
	}
	if ok, err := checker.CheckPredicate(ctx, "SELECT 1 AS [semi;colon]", ""); err != nil || !ok {
		t.Fatalf("bracketed identifier with semicolon in SQLite failed: ok=%v err=%v", ok, err)
	}
}

func TestCheckPredicateNoLockContentionRollbackJournal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	s := State{Databases: []string{"app.db"}}
	if err := s.Init(ctx, dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	r, err := s.Start(ctx, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Stop() })
	checker := r.(state.PredicateChecker)

	appDB, err := sql.Open("sqlite", filepath.Join(dir, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer appDB.Close()
	if _, err := appDB.Exec(`PRAGMA journal_mode=DELETE; CREATE TABLE events (id INTEGER PRIMARY KEY, ready INTEGER NOT NULL);`); err != nil {
		t.Fatal(err)
	}

	stopPoll := make(chan struct{})
	pollDone := make(chan error, 1)
	go func() {
		defer close(pollDone)
		for {
			select {
			case <-stopPoll:
				return
			default:
			}
			_, perr := checker.CheckPredicate(ctx, "SELECT COUNT(*) FROM events WHERE ready = 1", "")
			if perr != nil {
				pollDone <- perr
				return
			}
		}
	}()

	const totalWrites = 120
	for i := 1; i <= totalWrites; i++ {
		ready := 0
		if i == totalWrites {
			ready = 1
		}
		if _, err := appDB.Exec(`INSERT INTO events (id, ready) VALUES (?, ?)`, i, ready); err != nil {
			close(stopPoll)
			t.Fatalf("writer hit contention error at write %d: %v", i, err)
		}
	}
	close(stopPoll)
	if err := <-pollDone; err != nil {
		t.Fatalf("predicate reader error: %v", err)
	}
	ok, err := checker.CheckPredicate(ctx, "SELECT COUNT(*) FROM events WHERE ready = 1", "")
	if err != nil || !ok {
		t.Fatalf("expected true after final write: ok=%v err=%v", ok, err)
	}
}

func TestCheckPredicateJournalModesAndSnapshotCache(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"DELETE", "TRUNCATE", "PERSIST"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			s := State{Databases: []string{"app.db"}}
			if err := s.Init(ctx, dir, io.Discard); err != nil {
				t.Fatal(err)
			}
			r, err := s.Start(ctx, dir, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			rr := r.(*running)

			dbPath := filepath.Join(dir, "app.db")
			appDB, err := sql.Open("sqlite", dbPath)
			if err != nil {
				_ = r.Stop()
				t.Fatal(err)
			}
			appDB.SetMaxOpenConns(1)
			if _, err := appDB.Exec(`PRAGMA journal_mode=` + mode + `; CREATE TABLE jobs (id INTEGER PRIMARY KEY, ready INTEGER NOT NULL); INSERT INTO jobs VALUES (1, 1);`); err != nil {
				_ = appDB.Close()
				_ = r.Stop()
				t.Fatal(err)
			}
			if mode == "PERSIST" {
				jInfo, err := os.Stat(dbPath + "-journal")
				if err != nil || jInfo.Size() == 0 {
					_ = appDB.Close()
					_ = r.Stop()
					t.Fatalf("expected non-empty persisted journal file after commit: info=%v err=%v", jInfo, err)
				}
			}

			for i := range 10 {
				ok, err := rr.CheckPredicate(ctx, "SELECT COUNT(*) FROM jobs WHERE ready = 1", "")
				if err != nil || !ok {
					_ = appDB.Close()
					_ = r.Stop()
					t.Fatalf("poll %d (%s): ok=%v err=%v", i, mode, ok, err)
				}
			}
			if rr.predSeq != 1 {
				_ = appDB.Close()
				_ = r.Stop()
				t.Fatalf("mode %s copied %d times for 10 identical polls, want 1", mode, rr.predSeq)
			}

			if _, err := appDB.Exec(`UPDATE jobs SET ready = 2 WHERE id = 1`); err != nil {
				_ = appDB.Close()
				_ = r.Stop()
				t.Fatal(err)
			}
			ok, err := rr.CheckPredicate(ctx, "SELECT COUNT(*) FROM jobs WHERE ready = 2", "")
			if err != nil || !ok {
				_ = appDB.Close()
				_ = r.Stop()
				t.Fatalf("poll after update (%s): ok=%v err=%v", mode, ok, err)
			}
			if rr.predSeq != 2 {
				_ = appDB.Close()
				_ = r.Stop()
				t.Fatalf("mode %s expected predSeq=2 after write, got %d", mode, rr.predSeq)
			}

			predDir := rr.predDir
			_ = appDB.Close()
			if err := r.Stop(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(predDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("Stop did not remove predicate cache dir %s: err=%v", predDir, err)
			}
		})
	}
}

func TestCheckPredicateCopyErrorPropagates(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := State{Databases: []string{"app.db"}}
	if err := s.Init(ctx, dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	r, err := s.Start(ctx, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	rr := r.(*running)

	appDB, err := sql.Open("sqlite", filepath.Join(dir, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := appDB.Exec(`PRAGMA journal_mode=DELETE; CREATE TABLE jobs (id INTEGER PRIMARY KEY);`); err != nil {
		_ = appDB.Close()
		t.Fatal(err)
	}
	_ = appDB.Close()

	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	rr.predDir = filepath.Join(blocker, "nested")
	if _, err := rr.CheckPredicate(ctx, "SELECT COUNT(*) FROM jobs", ""); err == nil {
		t.Fatal("expected CheckPredicate to return copy error instead of false, nil")
	}
	rr.predDir = ""
}

func TestHelperSQLiteMemorySpill(t *testing.T) {
	dbPath := os.Getenv("DOPPEL_TEST_SQLITE_MEM_SPILL")
	if dbPath == "" {
		return
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode=MEMORY; PRAGMA cache_size=8; CREATE TABLE jobs(id INTEGER PRIMARY KEY, status TEXT); INSERT INTO jobs VALUES (1, 'pending'); CREATE TABLE filler(id INTEGER PRIMARY KEY, pad TEXT);`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`UPDATE jobs SET status = 'done' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	pad := strings.Repeat("x", 3000)
	for i := 1; i <= 60; i++ {
		if _, err := tx.Exec(`INSERT INTO filler(id, pad) VALUES (?, ?)`, i, pad); err != nil {
			t.Fatal(err)
		}
	}
	fmt.Println("SPILLED")
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		switch sc.Text() {
		case "ROLLBACK":
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			fmt.Println("ROLLED_BACK")
		case "COMMIT":
			if _, err := db.Exec(`UPDATE jobs SET status = 'done' WHERE id = 1`); err != nil {
				t.Fatal(err)
			}
			fmt.Println("COMMITTED")
			return
		}
	}
}

func TestCheckPredicateUncommittedMemoryJournalSpill(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	s := State{Databases: []string{"app.db"}}
	if err := s.Init(ctx, dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	r, err := s.Start(ctx, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	checker := r.(state.PredicateChecker)

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestHelperSQLiteMemorySpill$")
	cmd.Env = append(os.Environ(), "DOPPEL_TEST_SQLITE_MEM_SPILL="+filepath.Join(dir, "app.db"))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}()

	sc := bufio.NewScanner(stdout)
	expectLine := func(want string) {
		t.Helper()
		for sc.Scan() {
			if sc.Text() == want {
				return
			}
		}
		t.Fatalf("expected %q from helper, scan err=%v", want, sc.Err())
	}

	expectLine("SPILLED")
	if ok, err := checker.CheckPredicate(ctx, "SELECT 1 FROM jobs WHERE status = 'done'", ""); err != nil || ok {
		t.Fatalf("predicate matched uncommitted spilled MEMORY journal writes: ok=%v err=%v", ok, err)
	}

	if _, err := io.WriteString(stdin, "ROLLBACK\n"); err != nil {
		t.Fatal(err)
	}
	expectLine("ROLLED_BACK")
	if ok, err := checker.CheckPredicate(ctx, "SELECT 1 FROM jobs WHERE status = 'done'", ""); err != nil || ok {
		t.Fatalf("predicate matched rolled-back update: ok=%v err=%v", ok, err)
	}

	if _, err := io.WriteString(stdin, "COMMIT\n"); err != nil {
		t.Fatal(err)
	}
	expectLine("COMMITTED")
	if ok, err := checker.CheckPredicate(ctx, "SELECT 1 FROM jobs WHERE status = 'done'", ""); err != nil || !ok {
		t.Fatalf("expected committed row after rollback: ok=%v err=%v", ok, err)
	}
}

func TestCheckPredicateCanceledSkipsCopy(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := State{Databases: []string{"app.db"}}
	if err := s.Init(ctx, dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	r, err := s.Start(ctx, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	rr := r.(*running)

	appDB, err := sql.Open("sqlite", filepath.Join(dir, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := appDB.Exec(`PRAGMA journal_mode=DELETE; CREATE TABLE jobs (id INTEGER PRIMARY KEY); INSERT INTO jobs VALUES (1);`); err != nil {
		_ = appDB.Close()
		t.Fatal(err)
	}
	_ = appDB.Close()

	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := rr.CheckPredicate(cctx, "SELECT COUNT(*) FROM jobs", ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled predicate = %v, want context.Canceled", err)
	}
	if rr.predSeq != 0 {
		t.Fatalf("canceled predicate still copied snapshot file (predSeq=%d)", rr.predSeq)
	}
}

type cancelMidReadReader struct {
	reads   int
	cancel  context.CancelFunc
	chunkSz int
}

func (r *cancelMidReadReader) Read(p []byte) (int, error) {
	r.reads++
	if r.reads > 1 {
		return 0, errors.New("copyWithContext continued reading after cancellation")
	}
	n := r.chunkSz
	if n > len(p) {
		n = len(p)
	}
	r.cancel()
	return n, nil
}

func TestCopyWithContextCanceledMidCopy(t *testing.T) {
	cctx, cancel := context.WithCancel(context.Background())
	reader := &cancelMidReadReader{cancel: cancel, chunkSz: 64 << 10}
	err := copyWithContext(cctx, io.Discard, reader)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("copyWithContext = %v, want context.Canceled", err)
	}
	if reader.reads != 1 {
		t.Fatalf("expected copyWithContext to stop after 1 read, got %d", reader.reads)
	}
}

func TestCheckPredicateReplacedDBSameMetadata(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := State{Databases: []string{"app.db"}}
	if err := s.Init(ctx, dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	r, err := s.Start(ctx, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	rr := r.(*running)

	appPath := filepath.Join(dir, "app.db")
	repPath := filepath.Join(dir, "replacement.db")
	writeDB := func(p, status string) {
		db, err := sql.Open("sqlite", p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(fmt.Sprintf(`PRAGMA journal_mode=DELETE; CREATE TABLE jobs (id INTEGER PRIMARY KEY, status TEXT); INSERT INTO jobs VALUES (1, '%s');`, status)); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}

	writeDB(appPath, "pending")
	if ok, err := rr.CheckPredicate(ctx, "SELECT 1 FROM jobs WHERE status = 'matched'", ""); err != nil || ok {
		t.Fatalf("expected false before replace, got ok=%v err=%v", ok, err)
	}
	if rr.predSeq != 1 {
		t.Fatalf("expected 1 cached snapshot, got predSeq=%d", rr.predSeq)
	}

	origHdr, origInfo, origExists, err := readSQLiteHeader(appPath)
	if err != nil || !origExists {
		t.Fatalf("readSQLiteHeader orig: exists=%v err=%v", origExists, err)
	}

	writeDB(repPath, "matched")
	if err := os.Chtimes(repPath, origInfo.ModTime(), origInfo.ModTime()); err != nil {
		t.Fatal(err)
	}
	repHdr, repInfo, repExists, err := readSQLiteHeader(repPath)
	if err != nil || !repExists {
		t.Fatalf("readSQLiteHeader rep: exists=%v err=%v", repExists, err)
	}
	if repInfo.Size() != origInfo.Size() || !repInfo.ModTime().Equal(origInfo.ModTime()) || repHdr != origHdr {
		t.Fatalf("replacement metadata/header mismatch: orig=(%d,%v) rep=(%d,%v) hdrEq=%v", origInfo.Size(), origInfo.ModTime(), repInfo.Size(), repInfo.ModTime(), repHdr == origHdr)
	}
	if os.SameFile(origInfo, repInfo) {
		t.Fatal("expected distinct file identities before rename")
	}

	if err := os.Rename(repPath, appPath); err != nil {
		t.Fatal(err)
	}
	if ok, err := rr.CheckPredicate(ctx, "SELECT 1 FROM jobs WHERE status = 'matched'", ""); err != nil || !ok {
		t.Fatalf("expected true after replacing db with same metadata/header, got ok=%v err=%v", ok, err)
	}
	if rr.predSeq != 2 {
		t.Fatalf("expected snapshot cache miss on replaced file (predSeq=%d)", rr.predSeq)
	}
}
