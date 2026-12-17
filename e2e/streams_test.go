package e2e

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func TestStreamPerProgram(t *testing.T) {
	t.Parallel()
	e := &env{t: t, b: backend{"sqlite", "doppel.streams.json"}, app: fixtureApp(t, "streams", "", "", ""),
		store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	e.fork("base", "a")
	e.fork("base", "b")
	e.run("a", "")
	e.run("b", "")
	if d := e.diff("a", "b"); !d.Equal {
		t.Fatalf("the same code on two forks should give an empty diff: %+v", d)
	}
	e.run("a", "")

	rows := e.ids("a")
	sources := map[string]bool{}
	for _, r := range rows {
		sources[r.source] = true
	}
	for _, want := range []string{"seed", "seed-program-1", "seed-program-2", "app-1", "app-worker-1", "app-child-1", "app-2", "app-worker-2", "app-child-2"} {
		if !sources[want] {
			t.Fatalf("no ids from %s: %+v", want, rows)
		}
	}
	if len(rows) != 3+2*6 {
		t.Fatalf("want 15 rows, got %d: %+v", len(rows), rows)
	}
	pid := map[string]string{}
	for _, r := range rows[:9] {
		pid[r.source] = r.pid
	}
	distinct := map[string]string{}
	for _, s := range []string{"seed", "seed-program-1", "seed-program-2", "app-1", "app-child-1", "app-child-2"} {
		if other, dup := distinct[pid[s]]; dup {
			t.Errorf("%s and %s present the same pid %s", other, s, pid[s])
		}
		distinct[pid[s]] = s
	}
	if pid["app-worker-1"] != pid["app-1"] || pid["app-2"] != pid["app-1"] {
		t.Errorf("the app's requests and its worker should present one pid: %v", pid)
	}
	seen := map[string]string{}
	for i, r := range rows {
		for _, v := range []string{r.uuid, r.bytes, r.math} {
			if other, dup := seen[v]; dup {
				t.Errorf("%s (row %d) drew %s, as %s did", r.source, i, v, other)
			}
			seen[v] = fmt.Sprintf("%s (row %d)", r.source, i)
		}
	}
}

type idRow struct{ source, uuid, bytes, math, pid string }

func (e *env) ids(fork string) []idRow {
	e.t.Helper()
	var rows []idRow
	for _, table := range e.dump(filepath.Join(e.store, "forks", fork, "state")) {
		if table.Name != "ids" {
			continue
		}
		sorted := append(table.Rows[:0:0], table.Rows...)
		seq := func(r map[string]any) int { n, _ := strconv.Atoi(fmt.Sprint(r["seq"])); return n }
		sort.Slice(sorted, func(i, j int) bool { return seq(sorted[i]) < seq(sorted[j]) })
		for _, r := range sorted {
			rows = append(rows, idRow{fmt.Sprint(r["source"]), fmt.Sprint(r["uuid"]), fmt.Sprint(r["bytes"]), fmt.Sprint(r["math"]), fmt.Sprint(r["pid"])})
		}
	}
	if len(rows) == 0 {
		e.t.Fatalf("fork %s has no ids", fork)
	}
	for _, r := range rows {
		if strings.TrimSpace(r.uuid) == "" {
			e.t.Fatalf("a row without ids: %+v", rows)
		}
	}
	return rows
}
