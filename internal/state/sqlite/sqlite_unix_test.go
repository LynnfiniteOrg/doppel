//go:build unix

package sqlite

import (
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/state"
)

func TestDumpReadOnlySkipsFIFOSidecar(t *testing.T) {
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
	if _, err := db.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT); INSERT INTO t VALUES (1, 'fifo-safe');`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(dbPath+"-wal", 0o600); err != nil {
		t.Fatal(err)
	}
	s := State{Databases: []string{"app.db"}}
	tables, err := state.DumpCopy(ctx, s, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) != 1 || len(tables[0].Rows) != 1 || tables[0].Rows[0]["v"] != "fifo-safe" {
		t.Fatalf("unexpected tables: %+v", tables)
	}
}
