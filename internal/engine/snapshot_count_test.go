package engine

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotCountsRespectDumpLimit(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, setup string
		rows        int
		cache       bool
	}{
		{"many rows", `WITH RECURSIVE seq(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM seq WHERE x < 60000)
			INSERT INTO items SELECT x, printf('%0100d', x), x, NULL, x FROM seq;`, 60000, false},
		{"free pages", `INSERT INTO items(id, description) VALUES (1, zeroblob(5000000));
			UPDATE items SET description='small' WHERE id=1;`, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setup := `CREATE TABLE items(id INTEGER PRIMARY KEY, description TEXT, invoice_total INT, customer_address TEXT, timestamp_epoch INT);
				CREATE TABLE empty(id INT);` + tc.setup
			cmd := []string{exe, "-test.run=^TestCheckSQLHelper$", "--", setup}
			config, err := json.Marshal(map[string]any{
				"name":      "snapshot-count",
				"state":     map[string]any{"type": "sqlite", "databases": []string{"items.db"}},
				"snapshot":  map[string]any{"setup": [][]string{cmd}},
				"app":       map[string]any{"command": []string{exe, "-test.run=^TestSQLiteCoverageHelper$"}, "env": map[string]any{"COVERAGE_TEST_HELPER_ROLE": "app"}, "ready": map[string]any{"path": "/health", "timeout": "20s"}},
				"scenarios": map[string]any{"default": map[string]any{"command": []string{exe, "-test.run=^$"}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			p, _ := openProject(t, string(config))
			snap, err := p.Snapshot(t.Context(), "base", SnapshotOptions{})
			if err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(filepath.Join(snap.Path, "state", "items.db"))
			if err != nil || info.Size() <= maxStateDumpBytes {
				t.Fatalf("expected a large file, got %v (%v)", info, err)
			}
			if !maps.Equal(snap.Rows, map[string]int{"items": tc.rows, "empty": 0}) {
				t.Fatalf("unexpected row counts %v", snap.Rows)
			}
			if !tc.cache {
				if _, err := os.Stat(filepath.Join(snap.Path, stateDumpName)); !os.IsNotExist(err) {
					t.Fatalf("unexpected dump on oversized snapshot: %v", err)
				}
				return
			}
			tables, ok := readStateDump(snap.Path, snap.State)
			if !ok || len(tables) != 2 || len(tables[1].Rows) != 1 || tables[1].Rows[0]["description"] != "small" {
				t.Fatal("lost cacheable row in a database with free pages")
			}
		})
	}
}
