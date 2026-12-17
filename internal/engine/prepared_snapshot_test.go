package engine

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
)

func TestPreparedSnapshotTracksItsBuild(t *testing.T) {
	ctx := context.Background()
	p := newStore(t)
	at := time.Now().UTC()
	publish := func(value string, mode publishMode) *SnapshotMeta {
		t.Helper()
		tmp, err := os.MkdirTemp(p.Store, "prepared-")
		if err != nil {
			t.Fatal(err)
		}
		m := &SnapshotMeta{Name: "base", CreatedAt: at, State: config.State{Type: "sqlite", Databases: []string{"app.db"}}, Inputs: &inputs.Fingerprint{Version: inputs.Version, Config: map[string]string{}, Files: map[string]string{}}}
		if err := os.Mkdir(filepath.Join(tmp, "state"), 0o755); err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", filepath.Join(tmp, "state", "app.db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("CREATE TABLE items(id INTEGER PRIMARY KEY, value TEXT); INSERT INTO items VALUES(1, ?)", value); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(filepath.Join(tmp, "snapshot.json"), m); err != nil {
			t.Fatal(err)
		}
		if _, err := p.publish(ctx, "base", tmp, m, mode); err != nil {
			t.Fatal(err)
		}
		m.Path = p.snapshotDir("base")
		return m
	}
	first := publish("original", keepExisting)
	ranFork(t, p, "base", "old-a")
	ranFork(t, p, "base", "old-b")
	prepared, err := p.prepareSnapshot(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	at = at.Add(time.Second)
	publish("replacement", replaceExisting)
	again, err := p.prepareSnapshot(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.tables[0].Rows[0]["value"]; got != "original" {
		t.Fatalf("prepared replacement instead of original: %v", got)
	}
	ranFork(t, p, "base", "new-a")
	ranFork(t, p, "base", "new-b")
	for _, names := range [][]string{{"old-a", "old-b"}, {"new-a", "new-b"}} {
		err := p.withForkRead(ctx, names, prepared, func(read *forkRead) error {
			for _, side := range read.sides {
				if side.Changes.Count() != 0 {
					t.Fatalf("%s used the wrong baseline: %+v", side.Name, side.Changes)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestPreparedSnapshotLeavesPostgresSchedulingAlone(t *testing.T) {
	p := &Project{}
	prepared, err := p.prepareSnapshot(context.Background(), &SnapshotMeta{State: config.State{Type: "postgres"}})
	if prepared != nil || err != nil {
		t.Fatalf("Postgres prefetch: %v %v", prepared, err)
	}
}
