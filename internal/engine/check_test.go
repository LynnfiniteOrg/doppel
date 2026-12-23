package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/diff"
)

func TestLateControlForkUsesTheChecksBuild(t *testing.T) {
	p := newStore(t)
	first := buildFixture(t, p, "base", time.Now().UTC(), keepExisting)
	pinned, err := p.LoadSnapshot("base")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.forkSnapshot(pinned, "check-base"); err != nil {
		t.Fatal(err)
	}
	buildFixture(t, p, "base", first.CreatedAt.Add(time.Second), replaceExisting)
	p.collectRetired()
	f, err := p.forkBuildOf(context.Background(), pinned, "check-control")
	if err != nil {
		t.Fatal(err)
	}
	if !f.SnapshotCreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("control forked from build %v, want %v", f.SnapshotCreatedAt, first.CreatedAt)
	}
	var copied SnapshotMeta
	if err := readJSON(filepath.Join(p.forkDir("check-control"), "snapshot.json"), &copied); err != nil || !copied.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("control's files come from build %v (%v), want %v", copied.CreatedAt, err, first.CreatedAt)
	}
	m, current, err := p.snapshotBuild("base", f.SnapshotCreatedAt)
	if err != nil || current || !m.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("diff should find the control's build among retired builds: %v %v %v", m, current, err)
	}
}

func TestCheckScenarioSelection(t *testing.T) {
	c := &config.Config{Scenarios: map[string]config.Scenario{"default": {}, "book": {}, "replay": {Replay: "traffic.json"}}}
	names := func(picks []scenarioPick) (out []string) {
		for _, p := range picks {
			out = append(out, p.name)
		}
		return out
	}
	for _, tc := range []struct {
		name     string
		in, want []string
		code     ErrorCode
	}{
		{"default", nil, []string{"default"}, ""},
		{"all sorted", []string{"all"}, []string{"book", "default", "replay"}, ""},
		{"repeat order and dedup", []string{"replay", "book", "replay"}, []string{"replay", "book"}, ""},
		{"unknown", []string{"missing"}, nil, ErrScenarioNotFound},
		{"empty explicit name", []string{""}, nil, ErrScenarioNotFound},
		{"mixed all", []string{"missing", "all"}, nil, ErrUsage},
		{"repeated all", []string{"all", "all"}, nil, ErrUsage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := checkScenarios(c, "doppel.json", tc.in)
			if tc.code != "" {
				if !hasCode(err, tc.code) {
					t.Fatalf("want %s, got %v", tc.code, err)
				}
			} else if err != nil || !reflect.DeepEqual(names(got), tc.want) {
				t.Fatalf("got %v, %v; want %v", names(got), err, tc.want)
			}
		})
	}

	if got, _ := checkScenarios(c, "doppel.json", nil); got[0].request != "" {
		t.Fatalf("the default scenario is asked for by name: %+v", got)
	}
	if got, _ := checkScenarios(c, "doppel.json", []string{"book"}); got[0].request != "book" {
		t.Fatalf("a named scenario is asked for by name: %+v", got)
	}
	delete(c.Scenarios, "default")
	if _, err := checkScenarios(c, "doppel.json", nil); !hasCode(err, "scenario_required") {
		t.Fatal(err)
	}
	delete(c.Scenarios, "book")
	if got, err := checkScenarios(c, "doppel.json", nil); err != nil || !reflect.DeepEqual(names(got), []string{"replay"}) {
		t.Fatalf("%v: %v", got, err)
	}
}

func TestCheckForkNames(t *testing.T) {
	picks := func(names ...string) (out []scenarioPick) {
		for _, n := range names {
			out = append(out, scenarioPick{n, n})
		}
		return out
	}
	one := checkForkNames("check-1234abcd", picks("default"))
	if one[0] != (checkFork{"check-1234abcd-base", "check-1234abcd-branch", "check-1234abcd-control"}) {
		t.Fatalf("one scenario keeps the names it always had: %+v", one)
	}
	named := checkForkNames("check-1234abcd", picks("default", "double-booking"))
	if named[1].base != "check-1234abcd-double-booking-base" || named[0].control != "check-1234abcd-default-control" {
		t.Fatalf("%+v", named)
	}
	long := strings.Repeat("x", 35)
	for _, names := range [][]string{{"default", "with space"}, {"Smoke", "smoke"}, {"default", long + "y"}, {"default", ".hidden"}} {
		got := checkForkNames("check-1234abcd", picks(names...))
		if got[0].base != "check-1234abcd-1-base" || got[1].branch != "check-1234abcd-2-branch" {
			t.Fatalf("%q: names that can't be fork names fall back to positions: %+v", names, got)
		}
	}
	for _, f := range checkForkNames("check-1234abcd", picks("a", long)) {
		for _, name := range []string{f.base, f.branch, f.control, f.branch + "-still3"} {
			if err := checkName("fork", name); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestCheckSelectionFailsBeforeSnapshot(t *testing.T) {
	p, dir := openProject(t, twoScenarios)
	for _, tc := range []struct {
		o    CheckOptions
		code ErrorCode
	}{
		{CheckOptions{Code: dir, Control: "sometimes"}, ErrUsage},
		{CheckOptions{Code: dir}, ErrScenarioRequired},
		{CheckOptions{Code: dir, Scenarios: []string{"bad"}}, ErrScenarioNotFound},
		{CheckOptions{Code: dir, Scenarios: []string{"all", "a"}}, ErrUsage},
		{CheckOptions{Code: dir, Scenarios: []string{"a"}, Parallel: -1}, ErrUsage},
		{CheckOptions{Code: dir, Scenarios: []string{"a"}, Base: t.TempDir()}, ErrConfigNotFound},
	} {
		if r, err := p.Check(context.Background(), tc.o); !hasCode(err, tc.code) || r != nil {
			t.Fatalf("%+v: want %s and no result: %v %+v", tc.o, tc.code, err, r)
		}
		if _, err := os.Stat(p.Store); !os.IsNotExist(err) {
			t.Fatalf("selection created store: %v", err)
		}
	}
}

func TestForkKeeper(t *testing.T) {
	k := &forkKeeper{toFork: 2}
	if !k.hold(0, []string{"a-base", "a-branch"}) {
		t.Fatal("a finished scenario's forks must wait while scenarios remain to be forked")
	}
	if held := k.forked(false); held != nil {
		t.Fatalf("a failed fork keeps nothing; the held forks still keep the build: %v", held)
	}
	if !k.hold(1, []string{"b-base"}) {
		t.Fatal("one scenario still to fork")
	}
	if held := k.forked(true); len(held) != 2 || held[0].scenario != 0 || held[1].forks[0] != "b-base" {
		t.Fatalf("once every scenario is forked, every held fork can go: %+v", held)
	}
	if k.hold(2, []string{"c-base"}) || len(k.drain()) != 0 {
		t.Fatal("with nothing left to fork, scenarios remove their own forks")
	}
	k = &forkKeeper{toFork: 2}
	k.hold(0, []string{"a-base"})
	if held := k.forked(true); len(held) != 1 {
		t.Fatalf("a newer fork keeps the build, so held forks can go: %+v", held)
	}
}

func TestForkScenarioKeepsPartialForks(t *testing.T) {
	f := checkFork{"x-base", "x-branch", "x-control"}
	s := &ScenarioCheckResult{Forks: []string{}}
	err := forkScenario(s, f, ControlAlways, func(name string) error {
		if name == "x-branch" {
			return errorf("fork_exists", "fork %q exists", name)
		}
		return nil
	})
	if !hasCode(err, "fork_exists") || !s.Kept || len(s.Forks) != 1 || s.Forks[0] != "x-base" {
		t.Fatalf("%v %+v", err, s)
	}
	s = &ScenarioCheckResult{Forks: []string{}}
	if err := forkScenario(s, f, ControlAuto, func(string) error { return nil }); err != nil || len(s.Forks) != 2 || s.Kept {
		t.Fatalf("auto makes its control later, only when needed: %v %+v", err, s)
	}
}

func TestInterruptedCheckForksNothing(t *testing.T) {
	p, dir := openProject(t, twoScenarios)
	if err := os.MkdirAll(p.Store, 0o755); err != nil {
		t.Fatal(err)
	}
	buildFixture(t, p, "base", time.Now().UTC(), keepExisting)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r, err := p.Check(ctx, CheckOptions{Code: dir, Scenarios: []string{"all"}, AllowStale: true})
	if !errors.Is(err, context.Canceled) || r == nil || len(r.Forks) != 0 || r.Kept {
		t.Fatalf("%v %+v", err, r)
	}
	if forks, _ := os.ReadDir(filepath.Join(p.Store, "forks")); len(forks) != 0 {
		t.Fatalf("an interrupted check made forks: %v", forks)
	}
}

func TestCheckAndRunCostAccounting(t *testing.T) {
	dir := t.TempDir()
	rawCfg, err := json.Marshal(map[string]any{
		"name":  "cost-check",
		"state": map[string]any{"type": "sqlite"},
		"app": map[string]any{
			"command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperApp$"},
			"ready":   map[string]any{"path": "/health", "timeout": "10s"},
		},
		"run": map[string]any{
			"setup": [][]string{{os.Args[0], "-test.run=^TestConcurrencyHelperSetup$"}},
		},
		"scenarios": map[string]any{
			"a": map[string]any{"command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperScenario$"}},
			"b": map[string]any{"command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperScenario$"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "doppel.json")
	if err := os.WriteFile(cfgPath, rawCfg, 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Open(cfgPath, filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	snap, err := p.Snapshot(ctx, "base", SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if snap.DiskBytes <= 0 {
		t.Fatalf("snapshot DiskBytes = %d, want > 0", snap.DiskBytes)
	}
	if _, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "base", Size: intPtr(2)}); err != nil {
		t.Fatal(err)
	}

	fa, err := p.Fork(ctx, "base", "fa")
	if err != nil {
		t.Fatal(err)
	}
	fb, err := p.Fork(ctx, "base", "fb")
	if err != nil {
		t.Fatal(err)
	}
	if !fa.Pooled || fa.DiskBytes <= 0 {
		t.Fatalf("pooled fork = %+v", fa)
	}
	ra, err := p.Run(ctx, fa.Name, "a", dir)
	if err != nil || !ra.OK || ra.Cost == nil {
		t.Fatalf("Run(fa) = (%+v, %v)", ra, err)
	}
	if !ra.Cost.Pooled || ra.Cost.DiskBeforeBytes <= 0 || ra.Cost.DiskAfterBytes < ra.Cost.DiskBeforeBytes || ra.Cost.PeakDiskBytes < ra.Cost.DiskAfterBytes {
		t.Fatalf("ra.Cost = %+v", ra.Cost)
	}
	if _, err := p.Run(ctx, fb.Name, "a", dir); err != nil {
		t.Fatal(err)
	}
	loadedA, err := p.LoadFork(fa.Name)
	if err != nil || loadedA.DiskBytes < fa.InitialDiskBytes || loadedA.DeltaBytes != loadedA.DiskBytes-fa.InitialDiskBytes {
		t.Fatalf("loaded fork after run = (%+v, %v)", loadedA, err)
	}
	rep, err := p.Diff(ctx, fa.Name, fb.Name, "")
	if err != nil || rep.Cost == nil || rep.Cost.A == nil || rep.Cost.B == nil || rep.Cost.TotalDiskBytes <= 0 || rep.Cost.PeakDiskBytes < rep.Cost.TotalDiskBytes {
		t.Fatalf("Diff Cost = (%+v, %v)", rep, err)
	}
	_ = p.RemoveFork(fa.Name)
	_ = p.RemoveFork(fb.Name)

	if _, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "base", Size: intPtr(2)}); err != nil {
		t.Fatal(err)
	}
	res, err := p.Check(ctx, CheckOptions{
		Code:              dir,
		Scenarios:         []string{"all"},
		Parallel:          2,
		MaxConcurrentRuns: intPtr(1),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Cost == nil || res.Cost.ForksCreated != 4 || res.Cost.PooledForks != 2 || res.Cost.TotalDiskBytes <= 0 || res.Cost.PeakDiskBytes <= 0 {
		t.Fatalf("Check.Cost = %+v", res.Cost)
	}
	for _, sc := range res.Scenarios {
		if sc.Cost == nil || sc.Cost.ForksCreated != 2 || sc.Cost.TotalDiskBytes <= 0 {
			t.Fatalf("scenario %s Cost = %+v", sc.Name, sc.Cost)
		}
		if sc.Base == nil || sc.Base.Cost == nil || sc.Branch == nil || sc.Branch.Cost == nil {
			t.Fatalf("scenario %s missing run cost", sc.Name)
		}
	}
}

func TestCheckFinishesItsHistoryBeforeItReturns(t *testing.T) {
	dir := t.TempDir()
	rawCfg, err := json.Marshal(map[string]any{
		"name":  "history-check",
		"state": map[string]any{"type": "sqlite"},
		"app": map[string]any{
			"command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperApp$"},
			"ready":   map[string]any{"path": "/health", "timeout": "10s"},
		},
		"scenarios": map[string]any{
			"a": map[string]any{"command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperScenario$"}},
			"b": map[string]any{"command": []string{os.Args[0], "-test.run=^TestConcurrencyHelperScenario$"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "doppel.json")
	if err := os.WriteFile(cfgPath, rawCfg, 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Open(cfgPath, filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := p.Snapshot(ctx, "base", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	check := func() *CheckResult {
		t.Helper()
		res, err := p.Check(ctx, CheckOptions{Code: dir, Scenarios: []string{"all"}, Parallel: 2})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Scenarios) != 2 || res.Scenarios[0].Name != "a" || res.Scenarios[1].Name != "b" {
			t.Fatalf("scenarios = %+v", res.Scenarios)
		}
		return res
	}
	if p.history != nil {
		t.Fatal("the opened project defers its history")
	}
	res := check()
	if p.history != nil {
		t.Fatal("the check left its deferred history on the caller's project")
	}
	if runs := historyNames(t, p, "runs"); len(runs) != 4 {
		t.Fatalf("run history = %v, want four events", runs)
	}
	names := historyNames(t, p, "comparisons")
	if len(names) != 2 {
		t.Fatalf("comparison history = %v, want two events", names)
	}
	created := map[string]time.Time{}
	for _, name := range names {
		if strings.HasSuffix(name, ".tmp") {
			t.Fatalf("unfinished history event %s", name)
		}
		var c ComparisonHistory
		if err := readJSON(filepath.Join(p.Store, "history", "comparisons", name), &c); err != nil || c.Report == nil {
			t.Fatalf("comparison history %s = %+v, %v", name, c, err)
		}
		created[c.A] = c.CreatedAt
	}
	first, second := created[res.Scenarios[0].Base.Fork], created[res.Scenarios[1].Base.Fork]
	if first.IsZero() || second.IsZero() || second.Before(first) {
		t.Fatalf("comparisons were stamped out of scenario order: a at %v, b at %v", first, second)
	}
	for _, s := range res.Scenarios {
		for _, r := range []*RunResult{s.Base, s.Branch} {
			for _, w := range r.Warnings {
				if strings.Contains(w, "history") {
					t.Fatalf("scenario %s: unexpected warning %q", s.Name, w)
				}
			}
		}
	}

	if err := os.RemoveAll(filepath.Join(p.Store, "history")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.Store, "history"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	res = check()
	for _, s := range res.Scenarios {
		for _, r := range []*RunResult{s.Base, s.Branch} {
			found := 0
			for _, w := range r.Warnings {
				if strings.HasPrefix(w, "record run history: ") {
					found++
				}
			}
			if found != 1 {
				t.Fatalf("scenario %s fork %s: warnings = %q, want one about run history", s.Name, r.Fork, r.Warnings)
			}
		}
		found := 0
		for _, w := range s.Diff.Warnings {
			if strings.HasPrefix(w, "record comparison history: ") {
				found++
			}
		}
		if found != 1 {
			t.Fatalf("scenario %s: diff warnings = %q, want one about comparison history", s.Name, s.Diff.Warnings)
		}
	}
}

func TestCheckSavesComparisonsInScenarioOrder(t *testing.T) {
	p := newStore(t)
	saves := &comparisonSaves{p: p, reports: make([]*savedComparison, 4)}
	count := func() int {
		entries, _ := os.ReadDir(filepath.Join(p.Store, "history", "comparisons"))
		return len(entries)
	}
	report := func(name string) *diff.Report { return &diff.Report{A: name, B: name + "-branch", Equal: true} }
	saves.done(1, report("b"), time.Millisecond)
	if n := count(); n != 0 {
		t.Fatalf("saved %d comparisons before the first scenario finished", n)
	}
	saves.done(0, report("a"), time.Millisecond)
	if n := count(); n != 2 {
		t.Fatalf("saved %d comparisons, want 2", n)
	}
	saves.done(3, report("d"), time.Millisecond)
	if n := count(); n != 2 {
		t.Fatalf("saved %d comparisons past an unfinished scenario", n)
	}
	saves.done(2, nil, 0)
	if n := count(); n != 3 {
		t.Fatalf("saved %d comparisons, want 3", n)
	}
	late := &comparisonSaves{p: p, reports: make([]*savedComparison, 2)}
	late.done(1, report("f"), time.Millisecond)
	late.flush()
	if n := count(); n != 4 {
		t.Fatalf("flush saved %d comparisons in all, want 4", n)
	}
}
