package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
)

func snapshotForRuns(t *testing.T) *Project {
	t.Helper()
	p := newStore(t)
	p.inputDigests = &inputs.DigestCache{}
	fp, _, err := p.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	for _, dir := range []string{"state", files.Dir} {
		if err := os.MkdirAll(filepath.Join(tmp, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	m := &SnapshotMeta{Name: "base", CreatedAt: time.Now().UTC(), State: config.State{Type: "sqlite"}, Inputs: fp}
	if err := writeJSON(filepath.Join(tmp, "snapshot.json"), m); err != nil {
		t.Fatal(err)
	}
	if _, err := p.publish(t.Context(), "base", tmp, m, keepExisting); err != nil {
		t.Fatal(err)
	}
	return p
}

func addRun(t *testing.T, p *Project, fork string) {
	t.Helper()
	dirs, err := p.runDirs(fork)
	if err != nil {
		t.Fatal(err)
	}
	report, err := os.ReadFile(filepath.Join(dirs[0], "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(filepath.Dir(dirs[0]), "0002")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeRunReport(t, dir, []byte(strings.Replace(string(report), `"run": 1`, `"run": 2`, 1)))
}

func writeRunReport(t *testing.T, dir string, report []byte) {
	t.Helper()
	path := filepath.Join(dir, "run.json")
	if report == nil {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := os.WriteFile(path, report, 0o644); err != nil {
		t.Fatal(err)
	}
}

func damagedReports(t *testing.T, report []byte) map[string][]byte {
	t.Helper()
	without := func(field string) []byte {
		var fields map[string]any
		if err := json.Unmarshal(report, &fields); err != nil {
			t.Fatal(err)
		}
		if _, ok := fields[field]; !ok {
			t.Fatalf("a report has no %s: %s", field, report)
		}
		delete(fields, field)
		b, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	last := strings.LastIndex(string(report), "}")
	return map[string][]byte{
		"missing":              nil,
		"empty":                {},
		"only spaces":          []byte(" \n"),
		"filled with zeros":    make([]byte, len(report)),
		"cut after one byte":   report[:1],
		"cut in the middle":    report[:len(report)/2],
		"cut before the end":   report[:last],
		"not JSON":             []byte("this is not a report"),
		"followed by more":     append(append([]byte{}, report...), "}"...),
		"null":                 []byte("null"),
		"a list":               []byte("[]"),
		"a string":             []byte(`"ok"`),
		"an empty object":      []byte("{}"),
		"a field of bad type":  []byte(strings.Replace(string(report), `"ok": true`, `"ok": "yes"`, 1)),
		"no outcome":           without("ok"),
		"no fork":              without("fork"),
		"no run number":        without("run"),
		"no start time":        without("started_at"),
		"an outcome of null":   []byte(strings.Replace(string(report), `"ok": true`, `"ok": null`, 1)),
		"another kind of file": []byte(`{"name": "base", "created_at": "2026-01-02T03:04:05Z"}`),
	}
}

func TestUnreadableRunIsNeverCompared(t *testing.T) {
	p := snapshotForRuns(t)
	ctx := t.Context()
	forks := []string{"a", "b", "c"}
	for _, fork := range forks {
		ranFork(t, p, "base", fork)
	}
	report, err := os.ReadFile(filepath.Join(p.forkDir("a"), "runs", "0001", "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	unreadable := func(t *testing.T, err error, fork, run, why string) {
		t.Helper()
		if !hasCode(err, ErrRunUnreadable) {
			t.Fatalf("got %v, want %s", err, ErrRunUnreadable)
		}
		for _, want := range []string{"fork " + fork + " ", "run " + run + " can't be read: run.json is " + why, "Make a new fork"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%q does not say %q", err, want)
			}
		}
	}
	reset := func(t *testing.T, twoRuns ...string) {
		t.Helper()
		for _, fork := range forks {
			first := filepath.Join(p.forkDir(fork), "runs", "0001")
			writeRunReport(t, first, []byte(strings.Replace(string(report), `"fork": "a"`, `"fork": "`+fork+`"`, 1)))
			if err := os.RemoveAll(filepath.Join(filepath.Dir(first), "0002")); err != nil {
				t.Fatal(err)
			}
		}
		for _, fork := range twoRuns {
			addRun(t, p, fork)
		}
	}
	for _, side := range forks {
		for _, layout := range []struct {
			name    string
			twoRuns []string
			run     string
			whole   int
		}{
			{"one run more", []string{side}, "0002", 1},
			{"first of two", []string{side}, "0001", 1},
			{"equal numbers", forks, "0002", 1},
			{"only run", nil, "0001", 0},
		} {
			t.Run(side+"/"+layout.name, func(t *testing.T) {
				reset(t, layout.twoRuns...)
				if whole, err := p.Diff(ctx, "a", "b", "c"); err != nil || !whole.Equal {
					t.Fatalf("before the damage: %+v, %v", whole, err)
				}
				for name, damaged := range damagedReports(t, report) {
					t.Run(name, func(t *testing.T) {
						reset(t, layout.twoRuns...)
						writeRunReport(t, filepath.Join(p.forkDir(side), "runs", layout.run), damaged)
						why := "damaged"
						if damaged == nil {
							why = "missing"
						}
						_, err := p.Diff(ctx, "a", "b", "c")
						unreadable(t, err, side, layout.run, why)
						if side != "c" {
							_, err = p.Diff(ctx, "a", "b", "")
							unreadable(t, err, side, layout.run, why)
						}
						if f, err := p.LoadFork(side); err != nil || f.FailedRuns != 1 || f.Runs != layout.whole {
							t.Fatalf("list counts: %+v, %v", f, err)
						}
					})
				}
			})
		}
	}
}

func TestRunReportThatCannotBeOpened(t *testing.T) {
	p := snapshotForRuns(t)
	ranFork(t, p, "base", "a")
	ranFork(t, p, "base", "b")
	report := filepath.Join(p.forkDir("b"), "runs", "0001", "run.json")
	if err := os.Remove(report); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(report, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Diff(t.Context(), "a", "b", ""); !hasCode(err, ErrRunUnreadable) || strings.Contains(err.Error(), "is damaged") || strings.Contains(err.Error(), "is missing") {
		t.Fatalf("got %v", err)
	}
}

func TestUnreadableControlRunIsNeverReused(t *testing.T) {
	p := snapshotForRuns(t)
	ctx := t.Context()
	for fork, body := range map[string]string{"a": "id=1", "b": "id=2", "c": "id=3"} {
		ranFork(t, p, "base", fork)
		dir := filepath.Join(p.forkDir(fork), files.Dir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "out.txt"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	snap, err := p.LoadSnapshot("base")
	if err != nil {
		t.Fatal(err)
	}
	cache := newCheckCache(snap)
	_, _, cached, err := p.compareCheck(ctx, "a", "b", "", nil, nil, cache, false, true)
	if err != nil || cached == nil {
		t.Fatalf("cached %v, %v", cached, err)
	}
	if _, err := p.compareWithReusedBaseBranch(ctx, cached, "c", nil, nil, cache); err != nil {
		t.Fatalf("before the damage: %v", err)
	}
	addRun(t, p, "c")
	writeRunReport(t, filepath.Join(p.forkDir("c"), "runs", "0002"), nil)
	if _, err := p.compareCheckControl(ctx, cached, "a", "b", "c", nil, nil, cache); !hasCode(err, ErrRunUnreadable) || !strings.Contains(err.Error(), "fork c ") {
		t.Fatalf("got %v", err)
	}
}

func TestOldAndFailedRunsStayComparable(t *testing.T) {
	p := snapshotForRuns(t)
	for _, fork := range []string{"a", "b"} {
		ranFork(t, p, "base", fork)
		addRun(t, p, fork)
	}
	second := filepath.Join(p.forkDir("b"), "runs", "0002")
	for name, c := range map[string]struct{ report, warning string }{
		"the oldest fields only": {`{"fork":"b","run":2,"ok":true,"started_at":"2026-01-02T03:04:05Z"}`, ""},
		"fields from later":      {`{"fork":"b","run":2,"ok":true,"started_at":"2026-01-02T03:04:05Z","later":{"x":[1]}}`, ""},
		"space after the end":    {`{"fork":"b","run":2,"ok":true,"started_at":"2026-01-02T03:04:05Z"}` + "\n\n", ""},
		"a scenario that failed": {`{"fork":"b","run":2,"ok":false,"exit_code":1,"started_at":"2026-01-02T03:04:05Z"}`, "the scenario failed in 1 of its 2 runs"},
		"an app that died":       {`{"fork":"b","run":2,"ok":false,"app_exited_early":true,"started_at":"2026-01-02T03:04:05Z"}`, "the app died during 1 of its runs"},
		"a run that broke off":   {`{"fork":"b","run":2,"ok":false,"started_at":"2026-01-02T03:04:05Z","error":"app exited"}`, "fork b has 1 failed runs"},
	} {
		t.Run(name, func(t *testing.T) {
			writeRunReport(t, second, []byte(c.report))
			r, err := p.Diff(t.Context(), "a", "b", "")
			if err != nil || !r.Equal {
				t.Fatalf("%+v, %v", r, err)
			}
			if got := strings.Join(r.Warnings, "\n"); c.warning == "" && got != "" || !strings.Contains(got, c.warning) {
				t.Fatalf("warnings %q, want %q", got, c.warning)
			}
		})
	}
}

func TestForksThatAreRunningOrNeverRan(t *testing.T) {
	p := snapshotForRuns(t)
	ranFork(t, p, "base", "a")
	ranFork(t, p, "base", "b")
	if _, err := p.Fork(context.Background(), "base", "unrun"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Diff(t.Context(), "a", "unrun", ""); !hasCode(err, ErrForkNotRun) {
		t.Fatalf("a fork that never ran: %v", err)
	}
	addRun(t, p, "b")
	writeRunReport(t, filepath.Join(p.forkDir("b"), "runs", "0002"), nil)
	l, err := p.lockFork("b", true)
	if err != nil {
		t.Fatal(err)
	}
	defer l.unlock()
	if _, err := p.Diff(t.Context(), "a", "b", ""); !hasCode(err, ErrForkBusy) {
		t.Fatalf("a run that is still going: %v", err)
	}
}
