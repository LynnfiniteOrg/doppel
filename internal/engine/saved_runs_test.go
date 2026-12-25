package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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
		"no start time":        without("started_at"),
		"no counted calls":     without("calls"),
		"a count of null":      []byte(strings.Replace(string(report), `"calls": {}`, `"calls": {"app": null}`, 1)),
		"a count below zero":   []byte(strings.Replace(string(report), `"calls": {}`, `"calls": {"app": -1}`, 1)),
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
				own := strings.Replace(string(report), `"fork": "a"`, `"fork": "`+side+`"`, 1)
				if layout.run == "0002" {
					own = strings.Replace(own, `"run": 1`, `"run": 2`, 1)
				}
				for name, damaged := range damagedReports(t, []byte(own)) {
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

func TestReportOfAnotherRunIsNeverCompared(t *testing.T) {
	p := snapshotForRuns(t)
	ranFork(t, p, "base", "a")
	ranFork(t, p, "base", "b")
	dir := filepath.Join(p.forkDir("b"), "runs", "0001")
	for name, c := range map[string]struct {
		fork string
		run  int
		ok   bool
	}{
		"its own":                     {"b", 1, true},
		"the name in capital letters": {"B", 1, true},
		"another fork's":              {"a", 1, false},
		"no fork":                     {"", 1, false},
		"another run's":               {"b", 2, false},
		"no run":                      {"b", 0, false},
		"a run below zero":            {"b", -1, false},
	} {
		if err := writeJSON(filepath.Join(dir, "run.json"), RunResult{Fork: c.fork, Run: c.run, OK: true, Calls: map[string]int{}, StartedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		_, err := p.Diff(t.Context(), "a", "b", "")
		if c.ok && err != nil || !c.ok && (!hasCode(err, ErrRunUnreadable) || !strings.Contains(err.Error(), "run 0001 can't be read: run.json belongs to another run")) {
			t.Errorf("%s: %v", name, err)
		}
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
	refused := func(what string) {
		t.Helper()
		if _, err := p.compareCheckControl(ctx, cached, "a", "b", "c", nil, nil, cache); !hasCode(err, ErrRunUnreadable) || !strings.Contains(err.Error(), "fork c ") || !strings.Contains(err.Error(), "run 0002 ") {
			t.Fatalf("%s: got %v", what, err)
		}
	}
	refused("no report")
	writeRunReport(t, filepath.Join(p.forkDir("c"), "runs", "0002"), []byte(`{"fork":"c","run":2,"ok":true,"calls":{"app":1},"started_at":"2026-01-02T03:04:05Z"}`))
	refused("no calls")
}

func TestRunWithoutItsCallsIsNeverCompared(t *testing.T) {
	p := snapshotForRuns(t)
	ctx := t.Context()
	forks := []string{"a", "b", "c"}
	app := `{"seq":1,"service":"app","kind":"response","method":"GET","path":"/","status":200}` + "\n"
	stripe := `{"seq":2,"service":"stripe","kind":"request","method":"POST","path":"/v1/refunds"}` + "\n"
	whole := app + stripe + app
	setup := func(t *testing.T, twoRuns ...string) {
		t.Helper()
		for _, fork := range forks {
			dir := filepath.Join(p.forkDir(fork), "runs", "0001")
			writeRunReport(t, dir, []byte(`{"fork":"`+fork+`","run": 1,"ok":true,"calls":{"app":2,"stripe":1},"started_at":"2026-01-02T03:04:05Z"}`))
			second := filepath.Join(filepath.Dir(dir), "0002")
			if err := os.RemoveAll(second); err != nil {
				t.Fatal(err)
			}
			dirs := []string{dir}
			if slices.Contains(twoRuns, fork) {
				addRun(t, p, fork)
				dirs = append(dirs, second)
			}
			for _, dir := range dirs {
				if err := os.WriteFile(filepath.Join(dir, "calls.jsonl"), []byte(whole), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	for _, fork := range forks {
		ranFork(t, p, "base", fork)
	}
	const fewer, noCall = "calls.jsonl has fewer calls than run.json counted", "calls.jsonl has a line that is not a call"
	damages := map[string]struct{ calls, why string }{
		"missing":                   {"", "calls.jsonl is missing"},
		"empty":                     {"", fewer},
		"without its first call":    {stripe + app, fewer},
		"without its last call":     {app + stripe, fewer},
		"another service's call":    {app + app + app, fewer},
		"a line of null":            {app + stripe + "null\n", noCall},
		"null after all calls":      {whole + "null\n", noCall},
		"an empty object":           {whole + "{}\n", noCall},
		"cut in the first line":     {app[:20], "calls.jsonl: "},
		"cut in the last line":      {whole[:len(whole)-20], "calls.jsonl: "},
		"cut before the last brace": {whole[:len(whole)-2], "calls.jsonl: "},
		"a line that is not JSON":   {app + "lost\n" + stripe + app, "calls.jsonl: "},
		"a list on a line":          {whole + "[]\n", "calls.jsonl: "},
		"an empty line":             {app + "\n" + stripe + app, "calls.jsonl: "},
		"more after a call":         {app + stripe + strings.TrimSpace(app) + "}\n", "calls.jsonl: "},
		"two calls on a line":       {strings.Replace(whole, "\n", "", 1), "calls.jsonl: "},
		"filled with zeros":         {string(make([]byte, len(whole))), "calls.jsonl: "},
	}
	for _, side := range forks {
		for _, layout := range []struct {
			name    string
			twoRuns []string
			run     string
		}{
			{"one run more", []string{side}, "0002"},
			{"first of two", []string{side}, "0001"},
			{"equal numbers", forks, "0002"},
			{"only run", nil, "0001"},
		} {
			t.Run(side+"/"+layout.name, func(t *testing.T) {
				setup(t, layout.twoRuns...)
				if _, err := p.Diff(ctx, "a", "b", "c"); err != nil {
					t.Fatalf("before the damage: %v", err)
				}
				path := filepath.Join(p.forkDir(side), "runs", layout.run, "calls.jsonl")
				for name, damage := range damages {
					t.Run(name, func(t *testing.T) {
						if err := os.WriteFile(path, []byte(damage.calls), 0o644); err != nil {
							t.Fatal(err)
						}
						if name == "missing" {
							if err := os.Remove(path); err != nil {
								t.Fatal(err)
							}
						}
						_, err := p.Diff(ctx, "a", "b", "c")
						if want := "fork " + side + " can't be compared, because its run " + layout.run + " can't be read: " + damage.why; !hasCode(err, ErrRunUnreadable) || !strings.Contains(err.Error(), want) {
							t.Fatalf("got %v, want %q", err, want)
						}
					})
				}
			})
		}
	}
	for name, calls := range map[string]string{"no line end": strings.TrimSpace(whole), "a call after the count": whole + app, "windows line ends": strings.ReplaceAll(whole, "\n", "\r\n")} {
		setup(t)
		if err := os.WriteFile(filepath.Join(p.forkDir("b"), "runs", "0001", "calls.jsonl"), []byte(calls), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Diff(ctx, "a", "b", ""); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRunThatMadeNoCallsStaysComparable(t *testing.T) {
	p := snapshotForRuns(t)
	for _, fork := range []string{"a", "b"} {
		ranFork(t, p, "base", fork)
	}
	dir := filepath.Join(p.forkDir("b"), "runs", "0001")
	for _, counts := range []string{"{}", `{"app":0}`} {
		writeRunReport(t, dir, []byte(`{"fork":"b","run":1,"ok":true,"calls":`+counts+`,"started_at":"2026-01-02T03:04:05Z"}`))
		for _, file := range []bool{false, true} {
			path := filepath.Join(dir, "calls.jsonl")
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
			if file {
				if err := os.WriteFile(path, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if r, err := p.Diff(t.Context(), "a", "b", ""); err != nil || !r.Equal || len(r.Warnings) != 0 {
				t.Errorf("calls %s, file %t: %+v, %v", counts, file, r, err)
			}
		}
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
		"the oldest fields only": {`{"fork":"b","run":2,"ok":true,"calls":{},"started_at":"2026-01-02T03:04:05Z"}`, ""},
		"fields from later":      {`{"fork":"b","run":2,"ok":true,"calls":{},"started_at":"2026-01-02T03:04:05Z","later":{"x":[1]}}`, ""},
		"space after the end":    {`{"fork":"b","run":2,"ok":true,"calls":{},"started_at":"2026-01-02T03:04:05Z"}` + "\n\n", ""},
		"a scenario that failed": {`{"fork":"b","run":2,"ok":false,"calls":{},"exit_code":1,"started_at":"2026-01-02T03:04:05Z"}`, "the scenario failed in 1 of its 2 runs"},
		"an app that died":       {`{"fork":"b","run":2,"ok":false,"calls":{},"app_exited_early":true,"started_at":"2026-01-02T03:04:05Z"}`, "the app died during 1 of its runs"},
		"a run that broke off":   {`{"fork":"b","run":2,"ok":false,"calls":{},"started_at":"2026-01-02T03:04:05Z","error":"app exited"}`, "fork b has 1 failed runs"},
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
