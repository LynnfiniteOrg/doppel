package engine

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/state"
)

func TestForkDeltaValidation(t *testing.T) {
	for _, kind := range []string{"sqlite", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("PGSERVICE", "")
			t.Setenv("PGSERVICEFILE", "")
			t.Setenv("PGTZ", "UTC")
			s := &SnapshotMeta{Path: t.TempDir(), Name: "base", State: config.State{Type: kind}, CreatedAt: time.Now().UTC()}
			f := &ForkMeta{Path: t.TempDir(), Runs: 1, CreatedAt: time.Now().UTC()}
			for _, dir := range []string{s.Path, f.Path} {
				if err := os.Mkdir(filepath.Join(dir, "state"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "state", "db"), []byte("original"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			wanted := diff.Changes{"items": {Key: []string{"id"}, Changes: map[string]diff.Change{
				"[123]": {Kind: "update", Before: state.Row{"id": json.Number("123"), "value": nil}, After: state.Row{"id": json.Number("123"), "value": json.Number("12345678901234567890.100")}},
			}}}
			read := func() diff.Changes {
				d := readForkDelta(s, f, func() (string, error) { return deltaSignature(s.Path, s.State) })
				if d == nil {
					return nil
				}
				return d.Changes
			}
			if !writeForkDelta(s, f, wanted) || !reflect.DeepEqual(read(), wanted) {
				t.Fatalf("round trip returned %#v", read())
			}
			for name, mutate := range map[string]func(){
				"another build":         func() { s.CreatedAt = s.CreatedAt.Add(time.Second) },
				"another snapshot":      func() { s.Name = "replacement" },
				"another fork":          func() { f.CreatedAt = f.CreatedAt.Add(time.Second) },
				"new run":               func() { f.Runs++ },
				"failed run":            func() { f.FailedRuns++ },
				"changed configuration": func() { s.State.Database = "another" },
			} {
				origS, origF := *s, *f
				mutate()
				if read() != nil {
					t.Errorf("accepted %s", name)
				}
				*s, *f = origS, origF
			}
			if kind == "postgres" {
				t.Setenv("PGTZ", "Asia/Tokyo")
				if read() != nil {
					t.Fatal("accepted changes from another timezone")
				}
				t.Setenv("PGTZ", "UTC")
			}
			for _, dir := range []string{s.Path, f.Path} {
				path := filepath.Join(dir, "state", "db")
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("replaced"), 0600); err != nil {
					t.Fatal(err)
				}
				modified := info.ModTime()
				if kind == "postgres" {
					modified = modified.Add(time.Hour)
				}
				if err := os.Chtimes(path, modified, modified); err != nil {
					t.Fatal(err)
				}
				if read() != nil {
					t.Fatalf("missed edit in %s", dir)
				}
				if !writeForkDelta(s, f, wanted) || !reflect.DeepEqual(read(), wanted) {
					t.Fatal("failed to refresh stale changes")
				}
			}
			path := filepath.Join(f.Path, forkDeltaName)
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(path, info.Size()-3); err != nil {
				t.Fatal(err)
			}
			if read() != nil {
				t.Fatal("accepted a truncated cache")
			}
			b := &comparisonBuild{snapshot: s, signature: func() (string, error) { return deltaSignature(s.Path, s.State) }}
			start := b.beginDelta(f)
			if start == nil || saveForkDelta(s, f, wanted, nil, start) {
				t.Fatal("reader replaced an existing cache")
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{s.Path, f.Path} {
				start = b.beginDelta(f)
				if err := os.WriteFile(filepath.Join(dir, "state", "other"), []byte("new"), 0600); err != nil {
					t.Fatal(err)
				}
				if start == nil || saveForkDelta(s, f, wanted, nil, start) {
					t.Fatalf("saved stale changes after modification of %s", dir)
				}
			}
		})
	}
}

func TestSavedSetupRequiresExactBaseline(t *testing.T) {
	t.Setenv("PGSERVICE", "")
	t.Setenv("PGSERVICEFILE", "")
	s := &SnapshotMeta{Path: t.TempDir(), Name: "base", State: config.State{Type: "postgres"}}
	f := &ForkMeta{Path: t.TempDir(), Runs: 1, Name: "old"}
	for _, dir := range []string{s.Path, f.Path} {
		if err := os.Mkdir(filepath.Join(dir, "state"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	initial := []byte(`[{"name":"items","key":["id"],"columns":["id","v"],"rows":[{"id":1,"v":1}]}]`)
	file := filepath.Join(f.Path, baselineFile)
	write := func(value []byte) {
		t.Helper()
		if err := os.WriteFile(file, value, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(initial)
	original, _, err := readTables(file)
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	b := &comparisonBuild{
		snapshot:  s,
		signature: func() (string, error) { return deltaSignature(s.Path, s.State) },
		tables:    func() ([]state.Table, error) { reads++; return original, nil },
	}
	setup := &forkSetup{Baseline: sha256.Sum256(initial), Summary: map[string]diff.SetupSummary{}}
	proof := b.beginDelta(f)
	if proof == nil || !saveForkDelta(s, f, diff.Changes{}, setup, proof) {
		t.Fatal("could not save empty setup summary")
	}
	read := func() (*diff.Side, error) {
		side := &diff.Side{}
		return side, b.readChanges(t.Context(), f, nil, preparedFork{}, side, false)
	}
	if side, err := read(); err != nil || reads != 0 || len(side.Setup) != 0 {
		t.Fatalf("unchanged setup: %+v (%v), reads %d", side, err, reads)
	}
	write([]byte(strings.Replace(string(initial), `"v":1`, `"v":2`, 1)))
	if side, err := read(); err != nil || reads != 1 || side.Setup["items"].Updated != 1 {
		t.Fatalf("changed setup: %+v (%v), reads %d", side, err, reads)
	}
	write([]byte("["))
	if _, err := read(); err == nil {
		t.Fatal("saved summary masked a malformed baseline")
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if side, err := read(); err != nil || side.Setup != nil {
		t.Fatalf("missing baseline still produced setup changes: %+v (%v)", side, err)
	}
}

func TestUncacheableChanges(t *testing.T) {
	for _, summary := range []map[string]diff.SetupSummary{
		{"\xff": {TableRemoved: true}},
		{"items": {ColumnsAdded: []string{"\xff"}}},
		{"items": {ColumnsRemoved: []string{"\xff"}}},
	} {
		if (&forkSetup{Summary: summary}).valid() {
			t.Errorf("accepted setup containing invalid UTF-8: %#v", summary)
		}
	}
	for name, row := range map[string]state.Row{
		"invalid UTF-8":    {"value": "\xff"},
		"unsupported size": {"data": strings.Repeat("x", maxStateDumpBytes+1)},
		"empty row":        {},
	} {
		changes := diff.Changes{"items": {Changes: map[string]diff.Change{"key": {Kind: "insert", After: row}}}}
		if cacheableChanges(changes) {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestDeltaSignatureParallelDeterminismAndSingleByteEdits(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(filepath.Join(stateDir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	files := []string{
		"data.db",
		"data.db-wal",
		"data.db-shm",
		"auxiliary.db",
		"auxiliary.db-wal",
		filepath.Join("sub", "extra.db"),
	}
	for i, rel := range files {
		payload := bytes.Repeat([]byte{byte('a' + i)}, 4096*(i+1)+17)
		if err := os.WriteFile(filepath.Join(stateDir, rel), payload, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	st := config.State{Type: "sqlite"}

	prev := runtime.GOMAXPROCS(1)
	serialSig, err := deltaSignature(dir, st)
	runtime.GOMAXPROCS(prev)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 8 {
		got, err := deltaSignature(dir, st)
		if err != nil {
			t.Fatal(err)
		}
		if got != serialSig {
			t.Fatalf("iteration %d: parallel signature %s != serial %s", i, got, serialSig)
		}
	}

	for _, rel := range files {
		p := filepath.Join(stateDir, rel)
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		orig, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		mut := bytes.Clone(orig)
		mut[len(mut)/2] ^= 0x01
		if err := os.WriteFile(p, mut, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		changedSig, err := deltaSignature(dir, st)
		if err != nil {
			t.Fatal(err)
		}
		if changedSig == serialSig {
			t.Fatalf("single-byte edit in %s was not detected", rel)
		}
		if err := os.WriteFile(p, orig, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		restoredSig, err := deltaSignature(dir, st)
		if err != nil {
			t.Fatal(err)
		}
		if restoredSig != serialSig {
			t.Fatalf("restored signature mismatch for %s", rel)
		}
	}
}

func TestDeltaSignatureBudgetBounds(t *testing.T) {
	st := config.State{Type: "sqlite"}

	t.Run("ghost-sized-accepted", func(t *testing.T) {
		s := &SnapshotMeta{Path: t.TempDir(), Name: "base", State: st, CreatedAt: time.Now().UTC()}
		f := &ForkMeta{Path: t.TempDir(), Runs: 1, CreatedAt: time.Now().UTC()}
		for _, dir := range []string{s.Path, f.Path} {
			if err := os.Mkdir(filepath.Join(dir, "state"), 0o700); err != nil {
				t.Fatal(err)
			}
			dbPath := filepath.Join(dir, "state", "ghost.db")
			file, err := os.Create(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := file.Truncate(24 << 20); err != nil {
				file.Close()
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
		}
		want := diff.Changes{"posts": {Key: []string{"id"}, Changes: map[string]diff.Change{
			"[\"p1\"]": {Kind: "insert", After: state.Row{"id": "p1"}},
		}}}
		if !writeForkDelta(s, f, want) {
			t.Fatal("expected 24 MiB SQLite fork delta to be cached")
		}
		got := readForkDelta(s, f, func() (string, error) { return deltaSignature(s.Path, s.State) })
		if got == nil || !reflect.DeepEqual(got.Changes, want) {
			t.Fatalf("failed reading 24 MiB cached fork delta: %#v", got)
		}
	})

	t.Run("over-budget-rejected", func(t *testing.T) {
		dir := t.TempDir()
		stateDir := filepath.Join(dir, "state")
		if err := os.Mkdir(stateDir, 0o700); err != nil {
			t.Fatal(err)
		}
		for i := range 2 {
			file, err := os.Create(filepath.Join(stateDir, fmt.Sprintf("part%d.db", i)))
			if err != nil {
				t.Fatal(err)
			}
			if err := file.Truncate(maxDeltaSignatureBytes/2 + 1); err != nil {
				file.Close()
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := deltaSignature(dir, st); !errors.Is(err, errStateDumpTooLarge) {
			t.Fatalf("expected errStateDumpTooLarge, got %v", err)
		}
	})
}
