package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

const clockBase = "2026-01-05T09:00:00Z"

type eventRow struct {
	seq    int
	kind   string
	at     int64
	detail string
}

func (e *env) events(fork string) []eventRow {
	e.t.Helper()
	var rows []eventRow
	for _, table := range e.dump(filepath.Join(e.store, "forks", fork, "state")) {
		if table.Name != "events" {
			continue
		}
		for _, r := range table.Rows {
			seq, _ := strconv.Atoi(fmt.Sprint(r["seq"]))
			at, _ := strconv.ParseInt(fmt.Sprint(r["at"]), 10, 64)
			rows = append(rows, eventRow{seq, fmt.Sprint(r["kind"]), at, fmt.Sprint(r["detail"])})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].seq < rows[j].seq })
	return rows
}

func count(rows []eventRow, kind, prefix string) int {
	n := 0
	for _, r := range rows {
		if r.kind == kind && strings.HasPrefix(r.detail, prefix) {
			n++
		}
	}
	return n
}

func TestClockFixedStallsElapsedTime(t *testing.T) {
	t.Parallel()
	e := &env{t: t, b: backend{"sqlite", "doppel.clockfixed.json"}, app: fixtureApp(t, "clockstep", "", "", ""),
		store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	e.fork("base", "a")
	e.run("a", "")
	rows := e.events("a")
	base, _ := time.Parse(time.RFC3339, clockBase)
	for _, r := range rows {
		if r.at != base.UnixMilli() {
			t.Fatalf("with a fixed clock every event is at %d: %+v", base.UnixMilli(), r)
		}
	}
	if ok, stalled := count(rows, "charge", "cus_"), count(rows, "charge", "stalled"); ok != 10 || stalled != 20 {
		t.Errorf("want 10 calls passed and 20 stalled, got %d and %d", ok, stalled)
	}
	if n := count(rows, "saved", ""); n != 0 {
		t.Errorf("the debounce fired %d times under a fixed clock", n)
	}
	var snap map[string]any
	readJSONFile(t, filepath.Join(e.store, "snapshots", "base", "snapshot.json"), &snap)
	if _, ok := snap["clock_end"]; ok {
		t.Errorf("snapshot.json has clock_end without clock_step: %v", snap["clock_end"])
	}
	if _, err := os.Stat(filepath.Join(e.store, "forks", "a", "clock.json")); err == nil {
		t.Error("a fork has clock.json without clock_step")
	}
}

func TestClockStep(t *testing.T) {
	t.Parallel()
	e := &env{t: t, b: backend{"sqlite", "doppel.clockstep.json"}, app: fixtureApp(t, "clockstep", "", "", ""),
		store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	e.fork("base", "a")
	e.fork("base", "b")
	e.run("a", "")
	e.run("b", "")
	d := e.diff("a", "b")
	if !d.Equal {
		t.Fatalf("the same code on two forks should give an empty diff: %+v", d)
	}
	if a, b := details(e.events("a"), "ping"), details(e.events("b"), "ping"); len(a) != 2 || a[0] == "" || a[1] == "" || strings.Join(a, " ") != strings.Join(b, " ") {
		t.Fatalf("pings drew %v and %v, want the same two values on both forks", a, b)
	}
	once := e.events("a")
	e.run("a", "")
	rows := e.events("a")
	if len(rows) != 3*len(once)/2 {
		t.Fatalf("want three exercises' rows (seed and two runs), got %d after %d", len(rows), len(once))
	}
	per := len(rows) / 3
	seed, run1, run2 := rows[:per], rows[per:2*per], rows[2*per:]

	if ok, stalled := count(rows, "charge", "cus_"), count(rows, "charge", "stalled"); ok != 45 || stalled != 0 {
		t.Errorf("want 45 calls passed, got %d passed and %d stalled", ok, stalled)
	}
	if p := details(rows, "ping"); len(p) != 3 || p[0] == p[1] || p[1] == p[2] || p[0] == p[2] {
		t.Errorf("the seed's and two runs' pings should draw different values: %v", p)
	}
	for i, part := range [][]eventRow{seed, run1, run2} {
		if count(part, "saved", "") != 1 {
			t.Errorf("exercise %d: the debounced save should fire once: %+v", i, part)
		}
	}

	base, _ := time.Parse(time.RFC3339, clockBase)
	step := int64(500)
	if seed[0].at != base.UnixMilli()+step {
		t.Errorf("the seed's first request is at %d, want %d", seed[0].at, base.UnixMilli()+step)
	}
	for i := 1; i < len(rows); i++ {
		if rows[i].at < rows[i-1].at {
			t.Fatalf("time went backwards: %+v then %+v", rows[i-1], rows[i])
		}
	}
	var snap struct {
		ClockEnd string `json:"clock_end"`
	}
	readJSONFile(t, filepath.Join(e.store, "snapshots", "base", "snapshot.json"), &snap)
	end, err := time.Parse(time.RFC3339, snap.ClockEnd)
	if err != nil || end.UnixMilli() != seed[len(seed)-1].at {
		t.Fatalf("snapshot clock_end %q, want the last seed request's time %d", snap.ClockEnd, seed[len(seed)-1].at)
	}
	if run1[0].at != end.UnixMilli()+step {
		t.Errorf("the first run's first request is at %d, want %d", run1[0].at, end.UnixMilli()+step)
	}
	if run2[0].at != run1[len(run1)-1].at+step {
		t.Errorf("the second run's first request is at %d, want %d", run2[0].at, run1[len(run1)-1].at+step)
	}
	var fc struct {
		Clock string `json:"clock"`
	}
	readJSONFile(t, filepath.Join(e.store, "forks", "a", "clock.json"), &fc)
	if last, err := time.Parse(time.RFC3339, fc.Clock); err != nil || last.UnixMilli() != rows[len(rows)-1].at {
		t.Errorf("the fork's clock.json says %q, want %d", fc.Clock, rows[len(rows)-1].at)
	}

	for _, r := range rows {
		switch r.kind {
		case "charge":
			_, created, _ := strings.Cut(r.detail, "created=")
			if c, _ := strconv.ParseInt(created, 10, 64); c != r.at/1000 {
				t.Errorf("Stripe's created %s, the app's time %d: %+v", created, r.at, r)
			}
		case "client":
			if c, _ := strconv.ParseInt(r.detail, 10, 64); c != r.at-step {
				t.Errorf("the client saw %s, want %d: %+v", r.detail, r.at-step, r)
			}
		}
	}
	for i, r := range rows {
		if r.kind == "saved" && (i == 0 || rows[i-1].kind != "ping" || rows[i-1].at != r.at) {
			t.Errorf("the save should follow the ping at its time: %+v after %+v", r, rows[i-1])
		}
	}
}

func readJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func details(rows []eventRow, kind string) []string {
	var out []string
	for _, r := range rows {
		if r.kind == kind {
			out = append(out, r.detail)
		}
	}
	return out
}
