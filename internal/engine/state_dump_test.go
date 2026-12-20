package engine

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/state"
	"github.com/LynnfiniteOrg/doppel/internal/state/postgres"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/pgslot"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func TestMain(m *testing.M) {
	tmp, err := os.MkdirTemp("", "doppel-engine-test-cache-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("DOPPEL_PG_TEMPLATE_CACHE", filepath.Join(tmp, "pg-cache"))
	code := m.Run()
	_ = os.RemoveAll(tmp)
	os.Exit(code)
}

func buildStateDumpFixture(t *testing.T) (string, config.State, []state.Table) {
	t.Helper()
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(filepath.Join(stateDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "app.db"), []byte("db-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "sub", "meta"), []byte("1234"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := config.State{Type: "sqlite", Databases: []string{"app.db"}}
	tables := []state.Table{
		{
			Name:    "items",
			Key:     []string{"id", "tenant"},
			Columns: []string{"id", "tenant", "count", "flag", "note", "meta"},
			Rows: []state.Row{
				{
					"id":     "a",
					"tenant": json.Number("1"),
					"count":  json.Number("42.50"),
					"flag":   true,
					"note":   nil,
					"meta":   map[string]any{"tags": []any{"x", json.Number("2")}},
				},
			},
		},
		{Name: "empty", Key: []string{}, Columns: []string{"id"}, Rows: []state.Row{}},
	}
	if err := writeStateDump(dir, st, tables); err != nil {
		t.Fatal(err)
	}
	return dir, st, tables
}

func TestStateDumpRoundTrip(t *testing.T) {
	dir, st, want := buildStateDumpFixture(t)
	metaPath := filepath.Join(dir, "snapshot.json")
	if err := writeJSON(metaPath, &SnapshotMeta{Name: "base", State: st}); err != nil {
		t.Fatal(err)
	}
	var loaded SnapshotMeta
	if err := readJSON(metaPath, &loaded); err != nil {
		t.Fatal(err)
	}
	got, ok := readStateDump(dir, loaded.State)
	if !ok {
		t.Fatal("fresh state dump must be read for loaded SnapshotMeta.State")
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(dir, stateDumpName))
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Fatalf("state dump permissions %o must stay owner-only (0600)", mode)
		}
	}

	emptyDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(emptyDir, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeStateDump(emptyDir, st, nil); err != nil {
		t.Fatal(err)
	}
	if got, ok := readStateDump(emptyDir, st); !ok || len(got) != 0 {
		t.Fatalf("empty dump: %v %v", got, ok)
	}
}

func TestStateDumpNeverTrustedWhenStale(t *testing.T) {
	later := time.Now().Add(time.Hour)
	for name, mutate := range map[string]func(t *testing.T, dir string){
		"added": func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "state", "extra"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"removed": func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "state", "sub", "meta")); err != nil {
				t.Fatal(err)
			}
		},
		"resized": func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "state", "app.db"), []byte("db-bytes-longer"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"same size, newer mtime": func(t *testing.T, dir string) {
			p := filepath.Join(dir, "state", "app.db")
			if err := os.WriteFile(p, []byte("DB-BYTES"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(p, later, later); err != nil {
				t.Fatal(err)
			}
		},
		"corrupt dump": func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, stateDumpName), []byte("not-gzip"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"truncated gzip footer": func(t *testing.T, dir string) {
			p := filepath.Join(dir, stateDumpName)
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, b[:len(b)-8], 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"symlink dump": func(t *testing.T, dir string) {
			p := filepath.Join(dir, stateDumpName)
			target := filepath.Join(dir, "real-dump")
			if err := os.Rename(p, target); err != nil {
				t.Fatal(err)
			}
			symlink.Make(t, target, p)
		},
		"symlink inside state": func(t *testing.T, dir string) {
			p := filepath.Join(dir, "state", "app.db")
			target := filepath.Join(dir, "external.db")
			if err := os.Rename(p, target); err != nil {
				t.Fatal(err)
			}
			symlink.Make(t, target, p)
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir, st, _ := buildStateDumpFixture(t)
			mutate(t, dir)
			if _, ok := readStateDump(dir, st); ok {
				t.Fatalf("%s: stale state dump was trusted", name)
			}
		})
	}

	t.Run("different state config", func(t *testing.T) {
		dir, _, _ := buildStateDumpFixture(t)
		other := config.State{Type: "sqlite", Databases: []string{"app.db", "extra.db"}}
		if _, ok := readStateDump(dir, other); ok {
			t.Fatal("state dump for another config was trusted")
		}
	})

	t.Run("different postgres formatting env invalidates cache", func(t *testing.T) {
		dir := t.TempDir()
		stateDir := filepath.Join(dir, "state")
		if err := os.MkdirAll(stateDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stateDir, "PG_VERSION"), []byte("17\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		pgState := config.State{Type: "postgres", Database: "app"}
		t.Setenv("PGTZ", "UTC")
		if err := writeStateDump(dir, pgState, nil); err != nil {
			t.Fatal(err)
		}
		if _, ok := readStateDump(dir, pgState); !ok {
			t.Fatal("matching PGTZ should hit Postgres state dump cache")
		}
		t.Setenv("PGTZ", "Asia/Tokyo")
		if _, ok := readStateDump(dir, pgState); ok {
			t.Fatal("changed PGTZ must invalidate Postgres state dump cache")
		}
	})

	t.Run("PGSERVICE and PGSERVICEFILE bypass postgres cache", func(t *testing.T) {
		dir := t.TempDir()
		stateDir := filepath.Join(dir, "state")
		if err := os.MkdirAll(stateDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stateDir, "PG_VERSION"), []byte("17\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		pgState := config.State{Type: "postgres", Database: "app"}
		if err := writeStateDump(dir, pgState, nil); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"PGSERVICE", "PGSERVICEFILE"} {
			t.Run(key, func(t *testing.T) {
				t.Setenv(key, "custom-profile")
				if _, ok := readStateDump(dir, pgState); ok {
					t.Fatalf("%s set must bypass readStateDump", key)
				}
				dir2 := t.TempDir()
				if err := os.MkdirAll(filepath.Join(dir2, "state"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := writeStateDump(dir2, pgState, nil); !errors.Is(err, errStateDumpEnvBypassed) {
					t.Fatalf("%s set: writeStateDump got %v, want errStateDumpEnvBypassed", key, err)
				}
			})
		}
	})
}

func TestPostgresStateDumpBatches(t *testing.T) {
	t.Setenv("PGSERVICE", "")
	t.Setenv("PGSERVICEFILE", "")
	t.Setenv("PGTZ", "UTC")
	dir, _, tables := buildStateDumpFixture(t)
	st := config.State{Type: "postgres", Database: "fixture"}
	rows := make([]state.Row, 2*stateDumpBatchRows+1)
	for i := range rows {
		rows[i] = state.Row{"id": fmt.Sprintf("item-%05d", i), "amount": json.Number("9007199254740993.01"), "text": "line 1\nline 2"}
	}
	rows[stateDumpBatchRows] = nil
	tables = append(tables, state.Table{Name: "sales", Columns: []string{"id", "amount", "text"}, Rows: rows}, state.Table{Name: "none"})
	assertHit := func(t *testing.T) {
		t.Helper()
		got, ok := readStateDump(dir, st)
		if !ok || !reflect.DeepEqual(got, tables) {
			t.Fatalf("cache hit=%t, tables do not match", ok)
		}
	}
	entries, err := scanStateMetadata(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	legacy := stateDump{Version: 3, State: st, Files: entries, DumpEnv: currentStateDumpEnv(st), Tables: tables}
	if err := writeDumpFile(dir, stateDumpName, legacy); err != nil {
		t.Fatal(err)
	}
	assertHit(t)
	if err := writeStateDump(dir, st, tables); err != nil {
		t.Fatal(err)
	}
	assertHit(t)
	path := filepath.Join(dir, stateDumpName)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(original))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(gz)
	if err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSuffix(body, []byte("\n")), []byte("\n"))
	if gz.Comment != batchedDumpFormat || len(lines) != 5 {
		t.Fatalf("unexpected batch format %q with %d lines", gz.Comment, len(lines))
	}
	var header stateDumpData[cachedTable]
	if err := json.Unmarshal(lines[0], &header); err != nil {
		t.Fatal(err)
	}
	if header.Version != 4 || header.Tables[2].RowCount != len(rows) {
		t.Fatal("missing row count or wrong version")
	}
	t.Run("oversized final batch preserves prior cache", func(t *testing.T) {
		oversized := slices.Clone(tables)
		oversized[2].Rows = slices.Clone(rows)
		oversized[2].Rows[len(rows)-1] = state.Row{"text": strings.Repeat("<", maxStateDumpBytes/5)}
		if err := checkTablesCacheable(oversized, maxStateDumpBytes); err != nil {
			t.Fatal(err)
		}
		if err := writeStateDump(dir, st, oversized); !errors.Is(err, errStateDumpTooLarge) {
			t.Fatalf("expected encoding to exceed the cache limit, got %v", err)
		}
		assertHit(t)
	})
	rewrite := func(t *testing.T, data []byte) {
		t.Helper()
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		w.Comment = batchedDumpFormat
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	miss := func(t *testing.T) {
		t.Helper()
		if got, ok := readStateDump(dir, st); ok || got != nil {
			t.Fatal("accepted invalid batched state dump")
		}
	}
	t.Run("changed postgres environment", func(t *testing.T) {
		t.Setenv("PGTZ", "Asia/Tokyo")
		miss(t)
	})
	t.Run("connection service", func(t *testing.T) {
		t.Setenv("PGSERVICE", "other")
		miss(t)
	})
	for name, replacement := range map[string]string{
		"incomplete JSON": `{"batch":4`,
		"missing rows":    `{"batch":4,"rows":[]}`,
		"malformed row":   `{"batch":4,"rows":[42]}`,
		"excess rows":     `{"batch":4,"rows":[{},{}]}`,
		"duplicate batch": string(lines[3]),
		"trailing JSON":   string(lines[4]) + " {}",
		"extra line":      string(lines[4]) + "\n{}",
	} {
		t.Run(name, func(t *testing.T) {
			copyLines := slices.Clone(lines)
			copyLines[4] = []byte(replacement)
			rewrite(t, bytes.Join(copyLines, []byte("\n")))
			miss(t)
		})
	}
	t.Run("missing final batch", func(t *testing.T) {
		rewrite(t, bytes.Join(lines[:4], []byte("\n")))
		miss(t)
	})
	t.Run("invalid header count", func(t *testing.T) {
		header.Tables[2].RowCount = maxStateDumpBytes
		first, err := json.Marshal(header)
		if err != nil {
			t.Fatal(err)
		}
		copyLines := slices.Clone(lines)
		copyLines[0] = first
		rewrite(t, bytes.Join(copyLines, []byte("\n")))
		miss(t)
	})
	t.Run("truncated footer", func(t *testing.T) {
		if err := os.WriteFile(path, original[:len(original)-1], 0o600); err != nil {
			t.Fatal(err)
		}
		miss(t)
	})
	t.Run("stale metadata", func(t *testing.T) {
		if err := os.WriteFile(path, original, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "state", "new"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		miss(t)
	})
}

func TestStateDumpRejectsNonObjectRow(t *testing.T) {
	dir, st, _ := buildStateDumpFixture(t)
	var d stateDumpData[cachedTable]
	if !readDumpFile(dir, stateDumpName, &d) {
		t.Fatal("missing fixture dump")
	}
	d.Tables[0].Rows[0] = []any{"not a row"}
	if err := writeDumpFile(dir, stateDumpName, d); err != nil {
		t.Fatal(err)
	}
	if _, ok := readStateDump(dir, st); ok {
		t.Fatal("accepted a malformed cached row")
	}
}

func TestStateDumpSkipsInvalidUTF8AndSymlinksAndOversized(t *testing.T) {
	st := config.State{Type: "sqlite", Databases: []string{"app.db"}}
	bad := "bad\xffutf8"
	cases := map[string][]state.Table{
		"table name": {{Name: bad}},
		"key":        {{Name: "t", Key: []string{bad}}},
		"column":     {{Name: "t", Columns: []string{bad}}},
		"row key":    {{Name: "t", Rows: []state.Row{{bad: "ok"}}}},
		"row value":  {{Name: "t", Rows: []state.Row{{"k": bad}}}},
		"nested":     {{Name: "t", Rows: []state.Row{{"k": map[string]any{"x": []any{bad}}}}}},
	}
	for name, tables := range cases {
		t.Run("invalid utf8/"+name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "state"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := writeStateDump(dir, st, tables); err == nil {
				t.Fatalf("expected invalid UTF-8 (%s) to skip caching", name)
			}
			if _, err := os.Stat(filepath.Join(dir, stateDumpName)); !os.IsNotExist(err) {
				t.Fatalf("failed writeStateDump must not leave %s", stateDumpName)
			}
		})
	}

	t.Run("symlink in state prevents write", func(t *testing.T) {
		dir := t.TempDir()
		stateDir := filepath.Join(dir, "state")
		if err := os.MkdirAll(stateDir, 0o755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(dir, "outside.db")
		if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		symlink.Make(t, target, filepath.Join(stateDir, "app.db"))
		if err := writeStateDump(dir, st, nil); err == nil {
			t.Fatal("state containing a symlink must not be cached")
		}
	})

	t.Run("oversized dump skipped", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "state"), 0o755); err != nil {
			t.Fatal(err)
		}
		big := []state.Table{{
			Name:    "big",
			Columns: []string{"body"},
			Rows:    []state.Row{{"body": strings.Repeat("a", maxStateDumpBytes+1)}},
		}}
		if err := writeStateDump(dir, st, big); !errors.Is(err, errStateDumpTooLarge) {
			t.Fatalf("got %v, want errStateDumpTooLarge", err)
		}
		if _, err := os.Stat(filepath.Join(dir, stateDumpName)); !os.IsNotExist(err) {
			t.Fatalf("oversized writeStateDump must not leave %s", stateDumpName)
		}
	})

	t.Run("oversized gzip rejected on read", func(t *testing.T) {
		dir, st, _ := buildStateDumpFixture(t)
		entries, err := scanStateMetadata(filepath.Join(dir, "state"))
		if err != nil {
			t.Fatal(err)
		}
		validPrefix, err := json.Marshal(stateDump{
			Version: stateDumpVersion,
			State:   st,
			Files:   entries,
			Tables:  []state.Table{},
		})
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(filepath.Join(dir, stateDumpName))
		if err != nil {
			t.Fatal(err)
		}
		gz := gzip.NewWriter(f)
		if _, err := gz.Write(validPrefix); err != nil {
			t.Fatal(err)
		}
		chunk := []byte(strings.Repeat(" ", 64*1024))
		for n := 0; n <= maxStateDumpBytes; n += len(chunk) {
			if _, err := gz.Write(chunk); err != nil {
				t.Fatal(err)
			}
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if _, ok := readStateDump(dir, st); ok {
			t.Fatal("oversized gzip payload must be rejected")
		}
	})
}

func TestCheckReusesLivePostgresDump(t *testing.T) {
	t.Run("direct", func(t *testing.T) { checkLivePostgresDump(t, false, false) })
	t.Run("branch setup", func(t *testing.T) { checkLivePostgresDump(t, true, false) })
	t.Run("legacy snapshot", func(t *testing.T) { checkLivePostgresDump(t, true, true) })
}

func checkLivePostgresDump(t *testing.T, withSetup, legacy bool) {
	t.Helper()
	pgBin, err := postgres.BinDir()
	if err != nil {
		t.Skip(err)
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	psql := filepath.Join(pgBin, "psql")
	if runtime.GOOS == "windows" {
		psql += ".exe"
	}
	if _, err := os.Stat(psql); err != nil {
		t.Skip("psql not found alongside initdb")
	}
	pgslot.Acquire(t)
	psqlJSON, err := json.Marshal(psql)
	if err != nil {
		t.Fatal(err)
	}
	writeApp := func(dir, insertedValue string) {
		t.Helper()
		serverJS := `const http = require("node:http");
const srv = http.createServer((req, res) => { res.writeHead(200); res.end("ok"); });
srv.listen(Number(process.env.PORT), "127.0.0.1");
process.on("SIGTERM", () => srv.close(() => process.exit(0)));
`
		scenarioJS := fmt.Sprintf(`const { execFileSync } = require("node:child_process");
fetch(process.env.APP_URL + "/health").then(r => {
  if (!r.ok) process.exit(1);
  execFileSync(process.env.PSQL_BIN, [process.env.DB_URL, "-v", "ON_ERROR_STOP=1", "-c", "INSERT INTO items VALUES (2, '%s')"]);
});`, insertedValue)
		setup := ""
		if withSetup && insertedValue == "from-branch" {
			setup = fmt.Sprintf(`"setup": [[%s, "${DOPPEL_DATABASE_URL}", "-v", "ON_ERROR_STOP=1", "-c", "UPDATE items SET v = 'setup' WHERE id = 1"]]`, psqlJSON)
		}
		cfg := fmt.Sprintf(`{
  "name": "live-dump-test",
  "state": { "type": "postgres", "database": "app" },
  "snapshot": {
    "setup": [[%s, "${DOPPEL_DATABASE_URL}", "-v", "ON_ERROR_STOP=1", "-c", "CREATE TABLE items (id int PRIMARY KEY, v text); INSERT INTO items VALUES (1, 'seed')"]]
  },
  "run": {%s},
  "app": {
    "command": ["node", "server.cjs"],
    "env": { "PORT": "${DOPPEL_PORT}" },
    "ready": { "path": "/health", "timeout": "10s" }
  },
  "scenarios": {
    "default": {
      "command": ["node", "scenario.cjs"],
      "env": { "APP_URL": "${DOPPEL_APP_URL}", "DB_URL": "${DOPPEL_DATABASE_URL}", "PSQL_BIN": %s }
    },
    "repeat": {
      "command": ["node", "scenario.cjs"],
      "env": { "APP_URL": "${DOPPEL_APP_URL}", "DB_URL": "${DOPPEL_DATABASE_URL}", "PSQL_BIN": %[3]s }
    }
  }
}`, string(psqlJSON), setup, string(psqlJSON))
		for name, body := range map[string]string{
			"server.cjs":   serverJS,
			"scenario.cjs": scenarioJS,
			"doppel.json":  cfg,
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	baseDir := t.TempDir()
	branchDir := t.TempDir()
	writeApp(baseDir, "from-base")
	writeApp(branchDir, "from-branch")

	p, err := Open(filepath.Join(baseDir, "doppel.json"), filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int64
	prev := onPreparedForkHit
	onPreparedForkHit = func(string) { hits.Add(1) }
	t.Cleanup(func() { onPreparedForkHit = prev })

	var original map[string]stateFileEntry
	if legacy {
		s, err := p.Snapshot(context.Background(), "base", SnapshotOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := removeStateDump(s.Path); err != nil {
			t.Fatal(err)
		}
		original, err = scanStateMetadata(filepath.Join(s.Path, "state"))
		if err != nil {
			t.Fatal(err)
		}
	}
	res, err := p.Check(context.Background(), CheckOptions{Snapshot: "base", Code: branchDir, Keep: true})
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if legacy {
		dir := p.snapshotDir("base")
		if res.SnapshotBuilt || !stateFilesMatchMeta(filepath.Join(dir, "state"), original) {
			t.Fatal("upgrading the cache must leave the original cluster untouched")
		}
		if _, err := os.Stat(filepath.Join(dir, stateDumpName)); err != nil {
			t.Fatalf("missing verified snapshot dump: %v", err)
		}
	}
	wantRows, wantSetup := 1, 0
	if withSetup {
		wantRows, wantSetup = 2, 1
	}
	if !res.Changed || res.Diff == nil || res.Diff.Equal || len(res.Diff.Database) != wantRows || len(res.Diff.Setup) != wantSetup {
		t.Fatalf("expected %d row and %d setup differences, got %+v", wantRows, wantSetup, res.Diff)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("preparedFork hits = %d, want 2 (base and branch must reuse DumpAndStop live capture)", got)
	}
	if !withSetup {
		t.Run("parallel scenarios", func(t *testing.T) {
			for _, pooled := range []bool{false, true} {
				if pooled {
					if _, err := p.PoolWarm(t.Context(), PoolWarmOptions{Snapshot: "base", Size: intPtr(1)}); err != nil {
						t.Fatal(err)
					}
				}
				all, err := p.Check(t.Context(), CheckOptions{Snapshot: "base", Code: branchDir, Scenarios: []string{AllScenarios}, Parallel: 2, MaxConcurrentRuns: intPtr(4)})
				if err != nil {
					t.Fatal(err)
				}
				if len(all.Scenarios) != 2 || all.Cost.ForksCreated != 4 || all.Kept {
					t.Fatalf("expected two completed scenarios on four discarded forks: %+v", all.Cost)
				}
				for i, scenario := range all.Scenarios {
					if !scenario.Changed || !scenario.Base.OK || !scenario.Branch.OK || !reflect.DeepEqual(scenario.Diff.Database, res.Diff.Database) {
						t.Fatalf("changed report for %s: %+v", scenario.Name, scenario.Diff)
					}
					if scenario.Base.Cost.Pooled != (pooled && i == 0) || scenario.Branch.Cost.Pooled {
						t.Fatalf("unexpected pool order for %s", scenario.Name)
					}
				}
			}
		})
	}
	var cacheHits atomic.Int64
	prevCacheHook := onStateDumpCacheHit
	onStateDumpCacheHit = func(string) { cacheHits.Add(1) }
	t.Cleanup(func() { onStateDumpCacheHit = prevCacheHook })

	standalone, err := p.Diff(context.Background(), res.Base.Fork, res.Branch.Fork, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := cacheHits.Swap(0); got != int64(wantSetup) || !reflect.DeepEqual(standalone.Setup, res.Diff.Setup) {
		t.Fatalf("expected a baseline read only for setup, hits=%d, setup=%+v", got, standalone.Setup)
	}
	wantJSON, err := json.Marshal(standalone.Database)
	if err != nil {
		t.Fatal(err)
	}
	gotJSON, err := json.Marshal(res.Diff.Database)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("live-reused Check database diff != standalone Diff:\ngot:  %s\nwant: %s", gotJSON, wantJSON)
	}
	clearDeltas := func() {
		t.Helper()
		for _, name := range []string{res.Base.Fork, res.Branch.Fork} {
			if err := os.Remove(filepath.Join(p.forkDir(name), forkDeltaName)); err != nil {
				t.Fatal(err)
			}
		}
	}
	clearDeltas()
	reloaded, err := p.Diff(context.Background(), res.Base.Fork, res.Branch.Fork, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := cacheHits.Load(); got != 1 || !reflect.DeepEqual(reloaded.Database, standalone.Database) || !reflect.DeepEqual(reloaded.Setup, standalone.Setup) {
		t.Fatalf("uncached forks must use the snapshot dump once and preserve the report, hits=%d, database=%+v", got, reloaded.Database)
	}
	clearDeltas()
	if err := removeStateDump(p.snapshotDir("base")); err != nil {
		t.Fatal(err)
	}
	uncached, err := p.Diff(context.Background(), res.Base.Fork, res.Branch.Fork, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := cacheHits.Load(); got != 1 {
		t.Fatalf("cache hits after removing %s = %d, want 1 (must fall back to DumpCopy)", stateDumpName, got)
	}
	uncachedJSON, err := json.Marshal(uncached.Database)
	if err != nil {
		t.Fatal(err)
	}
	if string(uncachedJSON) != string(wantJSON) {
		t.Fatalf("uncached Postgres Diff != cached Diff:\nuncached: %s\ncached:   %s", uncachedJSON, wantJSON)
	}
	if !missingSnapshotDump(p.snapshotDir("base")) {
		t.Fatal("standalone comparison wrote to the snapshot")
	}
	for _, name := range []string{res.Base.Fork, res.Branch.Fork} {
		var d forkDelta
		if !readDumpFile(p.forkDir(name), forkDeltaName, &d) || d.Changes == nil {
			t.Fatalf("comparison did not save verified changes for %s", name)
		}
		if withSetup && name == res.Branch.Fork && (d.Setup == nil || d.Setup.Summary["items"].Updated != 1) {
			t.Fatalf("missing setup summary for %s: %+v", name, d.Setup)
		}
	}
	repeated, err := p.Diff(t.Context(), res.Base.Fork, res.Branch.Fork, "")
	if err != nil || !reflect.DeepEqual(repeated, standalone) {
		t.Fatalf("reading old forks twice changed the report: %+v (%v)", repeated, err)
	}
	if legacy {
		if !stateFilesMatchMeta(filepath.Join(p.snapshotDir("base"), "state"), original) {
			t.Fatal("standalone comparison changed the snapshot cluster")
		}
		t.Run("run from retired snapshot", func(t *testing.T) {
			ctx := context.Background()
			f, err := p.Fork(ctx, "base", "retained")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Snapshot(ctx, "base", SnapshotOptions{Replace: true}); err != nil {
				t.Fatal(err)
			}
			if _, err := p.Run(ctx, f.Name, "default", baseDir); err != nil {
				t.Fatal(err)
			}
			retired, current, err := p.snapshotBuild(f.Snapshot, f.SnapshotCreatedAt)
			if err != nil || current {
				t.Fatalf("expected retired build, current=%v, err=%v", current, err)
			}
			if _, ok := readStateDump(retired.Path, retired.State); !ok {
				t.Fatal("missing verified dump for the retired build")
			}
			if _, err := os.Stat(filepath.Join(f.Path, forkDeltaName)); err != nil {
				t.Fatal(err)
			}
		})
	}
}
