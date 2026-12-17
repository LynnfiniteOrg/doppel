package dashboard

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func TestComparisonLookupOnlyReadsSelectedHistory(t *testing.T) {
	root, store, run := fixture(t)
	runs := filepath.Join(store, "history", "runs")
	put(t, filepath.Join(runs, "bad.json"), map[string]string{"not": "a run"})
	put(t, filepath.Join(runs, "event.json"), engine.RunHistory{SchemaVersion: 1, RunResult: run})
	dir := filepath.Join(store, "history", "comparisons")
	value := engine.ComparisonHistory{
		SchemaVersion: engine.HistoryVersion, CreatedAt: time.Now().UTC(), A: "a", B: "b",
		Changes: map[string]int{"database": 1, "calls": 0, "emails": 0, "responses": 0, "blocked": 0, "setup": 0},
	}
	for _, name := range []string{"one.json", "two.json"} {
		value.A = name
		put(t, filepath.Join(dir, name), value)
	}
	all := collect([]string{root}, "")
	if len(all.Comparisons) != 2 || len(all.Warnings) == 0 {
		t.Fatal("expected both events and a malformed run warning")
	}
	for id, want := range all.comparisons {
		got := collectWith([]string{root}, "", detailQuery{comparison: id}, nil, true)
		if !got.found || len(got.runs) != 0 || len(got.Warnings) != 0 || len(got.comparisons) != 1 || !reflect.DeepEqual(got.comparisons[id], want) {
			t.Fatalf("selective lookup for %s read unrelated records or changed the report", id)
		}
	}
	selected := all.Comparisons[0]
	file := filepath.Join(dir, selected.A)
	h := handler(Options{Roots: []string{root}}, "127.0.0.1:7845")
	query := func(status int) Comparison {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/comparison?id="+selected.ID, nil)
		r.Host = "127.0.0.1:7845"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		var c Comparison
		if status == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil {
				t.Fatal(err)
			}
		}
		return c
	}
	if got := query(200); got.A != selected.A {
		t.Fatal("wrong event")
	}
	value.A = "new"
	put(t, file, value)
	if got := query(200); got.A != "new" {
		t.Fatal("returned stale data")
	}
	put(t, file, map[string]string{"not": "a report"})
	query(404)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	query(404)
	t.Run("symlink", func(t *testing.T) {
		other := filepath.Join(t.TempDir(), "outside.json")
		put(t, other, value)
		symlink.Make(t, other, file)
		query(404)
	})
}

func TestComparisonLookupHonorsDiscoveryBudget(t *testing.T) {
	_, store, run := fixture(t)
	history := filepath.Join(store, "history")
	put(t, filepath.Join(history, "runs", "event.json"), engine.RunHistory{SchemaVersion: 1, RunResult: run})
	put(t, filepath.Join(history, "comparisons", "record.json"), engine.ComparisonHistory{
		SchemaVersion: engine.HistoryVersion, CreatedAt: time.Now().UTC(), A: "main", B: "branch",
		Changes: map[string]int{"database": 1, "calls": 0, "emails": 0, "responses": 0, "blocked": 0, "setup": 0},
	})
	full := collect(nil, store)
	id := full.Comparisons[0].ID
	r, err := os.OpenRoot(store)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, limits := range []struct {
		entries int
		size    int64
	}{{1, scanMaxBytes}, {maxEntries, 2}} {
		s := &scan{detail: detailQuery{comparison: id}, bytes: limits.size, budget: limits.entries,
			runs: map[string]runDetail{}, comparisons: map[string]Comparison{}}
		s.history(r, full.Stores[0], ".")
		if s.found || len(s.comparisons) != 0 {
			t.Fatalf("bypassed scan limits %+v", limits)
		}
	}
}
