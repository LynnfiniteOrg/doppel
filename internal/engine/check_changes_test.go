package engine

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sync"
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
			"name":  "sqlite-check",
			"state": map[string]any{"type": "sqlite", "databases": []string{"items.db"}},
			"snapshot": map[string]any{"setup": [][]string{sqlCmd(`CREATE TABLE items(id INTEGER PRIMARY KEY, price INT);
				CREATE TABLE untouched(id TEXT PRIMARY KEY);
				INSERT INTO items VALUES (1,100),(2,100);
				WITH RECURSIVE seq(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM seq WHERE x < 1500)
				INSERT INTO untouched SELECT printf('%096d', x) FROM seq;`)}},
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
	t.Run("standalone", func(t *testing.T) {
		for _, name := range []string{"fresh", "edited"} {
			f, err := p.Fork(t.Context(), "base", name)
			if err != nil {
				t.Fatal(err)
			}
			if name == "edited" {
				db, err := sql.Open("sqlite", filepath.Join(f.Path, "state", "items.db"))
				if err != nil {
					t.Fatal(err)
				}
				_, err = db.Exec("UPDATE items SET price=110 WHERE id=1")
				if closeErr := db.Close(); err != nil || closeErr != nil {
					t.Fatalf("edit: %v, close: %v", err, closeErr)
				}
			}
			r, err := p.Run(t.Context(), name, "", "")
			if err != nil || !r.OK || !r.Coverage.TablesObserved {
				t.Fatalf("run %s: %+v, %v", name, r, err)
			}
			if len(r.Coverage.Tables) != map[string]int{"fresh": 1, "edited": 0}[name] {
				t.Fatalf("covered pre-run edits on %s: %+v", name, r.Coverage.Tables)
			}
		}
		report, err := p.Diff(t.Context(), "fresh", "edited", "")
		if err != nil || !report.Equal {
			t.Fatalf("fork-relative coverage leaked into snapshot-relative diff: %+v %v", report, err)
		}
		delta := filepath.Join(p.forkDir("fresh"), forkDeltaName)
		if _, err := os.Stat(delta); err != nil {
			t.Fatal(err)
		}
		r, err := p.Run(t.Context(), "fresh", "", "")
		if err != nil || !r.OK || !r.Coverage.TablesObserved || len(r.Coverage.Tables) != 0 {
			t.Fatalf("second run: %+v, %v", r, err)
		}
		if _, err := os.Stat(delta); !os.IsNotExist(err) {
			t.Fatalf("second run kept stale changes: %v", err)
		}
	})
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
			for _, f := range []*RunResult{r.Base, r.Branch, r.Control} {
				path := filepath.Join(p.forkDir(f.Fork), forkDeltaName)
				if f == r.Branch && tc.setup != "" {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						t.Fatalf("post-setup changes cannot represent snapshot-relative changes: %v", err)
					}
				} else if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			names := []string{r.Base.Fork, r.Branch.Fork, r.Control.Fork}
			if tc.name == "update" {
				if err := p.withForkRead(t.Context(), names, nil, func(*forkRead) error { return nil }); err != nil {
					t.Fatal(err)
				}
				for _, name := range names {
					if _, err := os.Stat(filepath.Join(p.forkDir(name), forkDeltaName)); !os.IsNotExist(err) {
						t.Fatalf("low-level read populated %s: %v", name, err)
					}
				}
				var wg sync.WaitGroup
				for range 4 {
					wg.Go(func() {
						got, err := p.Diff(t.Context(), names[0], names[1], names[2])
						if err != nil || !reflect.DeepEqual(got, full) {
							t.Errorf("concurrent diff disagreed: %+v (%v)", got, err)
						}
					})
				}
				wg.Wait()
				for _, name := range names {
					dir := p.forkDir(name)
					var cached forkDelta
					if !readDumpFile(dir, forkDeltaName, &cached) || cached.Changes == nil {
						t.Fatalf("missing changes for %s", name)
					}
					if files, err := filepath.Glob(filepath.Join(dir, ".state.dump-*")); err != nil || len(files) != 0 {
						t.Fatalf("staging files %v, err %v", files, err)
					}
				}
			}
			uncached, err := p.Diff(t.Context(), r.Base.Fork, r.Branch.Fork, r.Control.Fork)
			if err != nil || !reflect.DeepEqual(uncached.Database, full.Database) || !reflect.DeepEqual(uncached.Setup, full.Setup) {
				t.Fatalf("inconsistent uncached diff: %+v (%v)", uncached, err)
			}
		})
	}
}
