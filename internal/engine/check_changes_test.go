package engine

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/envvars"
)

func TestPreparedChangesRequireSameBuildAndRun(t *testing.T) {
	now := time.Now().UTC()
	snap := &SnapshotMeta{Name: "base", CreatedAt: now}
	prepared := &preparedSnapshot{name: snap.Name, built: now}
	fork := &ForkMeta{CreatedAt: now, Runs: 1}
	capture := preparedFork{ok: true, createdAt: now, runs: 1, changes: diff.Changes{}}
	if !capture.matches(fork, snap, prepared) {
		t.Fatal("matching first run was discarded")
	}
	if capture.matches(fork, snap, nil) ||
		capture.matches(fork, &SnapshotMeta{Name: "other", CreatedAt: now}, prepared) ||
		capture.matches(fork, &SnapshotMeta{Name: snap.Name, CreatedAt: now.Add(time.Second)}, prepared) {
		t.Fatal("reused changes with a different baseline")
	}
	for _, changed := range []ForkMeta{
		{CreatedAt: now.Add(time.Second), Runs: 1},
		{CreatedAt: now, Runs: 2},
		{CreatedAt: now, Runs: 1, FailedRuns: 1},
	} {
		if capture.matches(&changed, snap, prepared) {
			t.Fatalf("reused changes after fork changed: %+v", changed)
		}
	}
}

func TestCheckSQLHelper(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "--" || os.Getenv(envvars.SQLitePath) == "" {
		return
	}
	db, err := sql.Open("sqlite", os.Getenv(envvars.SQLitePath))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(os.Args[len(os.Args)-1]); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSQLiteCheckMatchesFullReads(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sqlCmd := func(q string) []string { return []string{exe, "-test.run=^TestCheckSQLHelper$", "--", q} }
	config := func(change, setup string) string {
		t.Helper()
		cfg := map[string]any{
			"name":      "sqlite-check",
			"state":     map[string]any{"type": "sqlite", "databases": []string{"items.db"}},
			"snapshot":  map[string]any{"setup": [][]string{sqlCmd("CREATE TABLE items(id INTEGER PRIMARY KEY, price INT); CREATE TABLE untouched(id TEXT PRIMARY KEY); INSERT INTO items VALUES (1,100),(2,100);")}},
			"app":       map[string]any{"command": []string{exe, "-test.run=^TestSQLiteCoverageHelper$"}, "env": map[string]any{"COVERAGE_TEST_HELPER_ROLE": "app"}, "ready": map[string]any{"path": "/health", "timeout": "20s"}},
			"scenarios": map[string]any{"default": map[string]any{"command": sqlCmd(change)}},
		}
		if setup != "" {
			cfg["run"] = map[string]any{"setup": [][]string{sqlCmd(setup)}}
		}
		b, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	p, _ := openProject(t, config("UPDATE items SET price=110 WHERE id=1", ""))
	if _, err := p.Snapshot(t.Context(), "base", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, setup, change string }{
		{"update", "", "UPDATE items SET price=111 WHERE id=1"},
		{"schema", "", "ALTER TABLE items ADD COLUMN note TEXT; UPDATE items SET price=111, note='sale' WHERE id=1"},
		{"branch setup", "UPDATE items SET price=99 WHERE id=2", "UPDATE items SET price=111 WHERE id=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			branch := t.TempDir()
			if err := os.WriteFile(filepath.Join(branch, "doppel.json"), []byte(config(tc.change, tc.setup)), 0600); err != nil {
				t.Fatal(err)
			}
			r, err := p.Check(t.Context(), CheckOptions{Code: branch, Keep: true, Control: ControlAuto})
			if err != nil || !r.Changed || r.Control == nil || !r.Branch.OK || !r.Base.OK || !r.Control.OK || !r.Branch.Coverage.TablesObserved {
				t.Fatalf("check: %+v, %v", r, err)
			}
			if tc.name != "schema" && (!reflect.DeepEqual(r.Branch.Coverage.Tables, []TableCoverage{{Name: "items", Updates: 1}}) || !reflect.DeepEqual(r.Branch.Coverage.UntouchedTables, []string{"untouched"})) {
				t.Fatalf("branch coverage: %+v", r.Branch.Coverage)
			}
			full, err := p.Diff(t.Context(), r.Base.Fork, r.Branch.Fork, r.Control.Fork)
			if err != nil {
				t.Fatal(err)
			}
			if full.Equal || len(full.Database) == 0 || !reflect.DeepEqual(full.Database, r.Diff.Database) || !reflect.DeepEqual(full.Setup, r.Diff.Setup) || (len(full.Setup) != 0) != (tc.setup != "") {
				t.Fatalf("different full and prepared results: full rows %d, prepared %d", len(full.Database), len(r.Diff.Database))
			}
		})
	}
}
