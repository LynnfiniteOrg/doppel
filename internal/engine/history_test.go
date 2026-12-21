package engine

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
)

func TestDurableHistory(t *testing.T) {
	p := &Project{Store: t.TempDir()}
	r := &RunResult{Fork: "a", Run: 1, StartedAt: time.Now(), OK: true, Output: "not journaled"}
	if err := p.recordRun(r); err != nil {
		t.Fatal(err)
	}
	if err := p.recordRun(r); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(p.Store, "history", "runs"))
	if err != nil || len(entries) != 2 {
		t.Fatalf("collision: %v %v", entries, err)
	}
	var h RunHistory
	if err := readJSON(filepath.Join(p.Store, "history", "runs", entries[0].Name()), &h); err != nil || h.SchemaVersion != 1 || h.Output != "" || h.Fork != "a" {
		t.Fatalf("history: %+v %v", h, err)
	}
	report := &diff.Report{A: "a", B: "b", Database: []diff.RowDiff{{Table: string(make([]byte, HistoryLimit))}}}
	if err := p.recordComparison(report, time.Second); err != nil {
		t.Fatal(err)
	}
	entries, err = os.ReadDir(filepath.Join(p.Store, "history", "comparisons"))
	if err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
	var c ComparisonHistory
	if err := readJSON(filepath.Join(p.Store, "history", "comparisons", entries[0].Name()), &c); err != nil || c.Report != nil || c.Changes["database"] != 1 || len(c.Warnings) == 0 || len(report.Warnings) == 0 {
		t.Fatalf("oversize: %+v %v", c, err)
	}
}

func TestHistoryLeavesOutExpectations(t *testing.T) {
	p := &Project{Store: t.TempDir()}
	report := &diff.Report{A: "a", B: "b", Expectations: &diff.ExpectationResult{AsExpected: true}}
	if err := p.recordComparison(report, time.Second); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(p.Store, "history", "comparisons"))
	if err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
	var c ComparisonHistory
	if err := readJSON(filepath.Join(p.Store, "history", "comparisons", entries[0].Name()), &c); err != nil || c.Report == nil || c.Report.Expectations != nil {
		t.Fatalf("history kept expectations: %+v %v", c.Report, err)
	}
	if report.Expectations == nil {
		t.Fatal("recording history removed the caller's expectations")
	}
}

func TestHistoryRetainsComparisonCostWhenTruncated(t *testing.T) {
	p := &Project{Store: t.TempDir()}
	cost := &diff.ReportCost{
		A:              &diff.ForkCost{CloneMethod: "copy", Pooled: true, DiskBytes: 512},
		B:              &diff.ForkCost{CloneMethod: "copy", DiskBytes: 640, DeltaBytes: 128},
		TotalDiskBytes: 1152,
		PeakDiskBytes:  1280,
	}
	report := &diff.Report{
		A:        "a",
		B:        "b",
		Cost:     cost,
		Database: []diff.RowDiff{{Table: string(make([]byte, HistoryLimit))}},
	}
	if err := p.recordComparison(report, time.Second); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(p.Store, "history", "comparisons"))
	if err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
	var c ComparisonHistory
	if err := readJSON(filepath.Join(p.Store, "history", "comparisons", entries[0].Name()), &c); err != nil {
		t.Fatal(err)
	}
	if c.Report != nil || c.Cost == nil || c.Cost.TotalDiskBytes != 1152 || c.Cost.A == nil || !c.Cost.A.Pooled {
		t.Fatalf("truncated comparison history = %+v", c)
	}
}

func TestBuildReportCostIncludesRetainedRunPeak(t *testing.T) {
	dirA := t.TempDir()
	runDir := filepath.Join(dirA, "runs", "0001")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(runDir, "run.json"), RunResult{
		Fork: "a",
		Run:  1,
		Cost: &RunCost{PeakDiskBytes: 5000},
	}); err != nil {
		t.Fatal(err)
	}
	cost := buildReportCost([]*ForkMeta{
		{Name: "a", Path: dirA, DiskBytes: 1000},
		{Name: "b", Path: t.TempDir(), DiskBytes: 1200},
	})
	if cost.TotalDiskBytes != 2200 || cost.PeakDiskBytes != 6200 {
		t.Fatalf("buildReportCost = %+v, want TotalDiskBytes=2200 PeakDiskBytes=6200", cost)
	}
}

func TestDurableHistoryRetainsRunCost(t *testing.T) {
	p := &Project{Store: t.TempDir()}
	r := &RunResult{
		Fork:      "a",
		Run:       1,
		StartedAt: time.Now().UTC(),
		OK:        true,
		Cost: &RunCost{
			CloneMethod:     "copy",
			Pooled:          true,
			DiskBeforeBytes: 1000,
			DiskAfterBytes:  1500,
			DiskDeltaBytes:  500,
			PeakDiskBytes:   1800,
			Timings:         RunTimings{WaitMS: 3, StateMS: 5, ScenarioMS: 10},
		},
	}
	if err := p.recordRun(r); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(p.Store, "history", "runs"))
	if err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
	var h RunHistory
	if err := readJSON(filepath.Join(p.Store, "history", "runs", entries[0].Name()), &h); err != nil {
		t.Fatal(err)
	}
	if h.Cost == nil || !h.Cost.Pooled || h.Cost.DiskDeltaBytes != 500 || h.Cost.PeakDiskBytes != 1800 || h.Cost.Timings.WaitMS != 3 {
		t.Fatalf("run history cost = %#v", h.Cost)
	}
}

func historyNames(t *testing.T, p *Project, kind string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(p.Store, "history", kind))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestDeferredHistoryKeepsTheEventAsRecorded(t *testing.T) {
	p := &Project{Store: t.TempDir(), history: &historyWrites{}}
	r := &RunResult{Fork: "a", Run: 1, StartedAt: time.Now().UTC(), OK: true, Warnings: []string{"first"}}
	if err := p.recordRun(r); err != nil {
		t.Fatal(err)
	}
	r.OK = false
	r.Warnings[0] = "changed later"
	report := &diff.Report{A: "a", B: "b", Equal: true}
	p.saveComparison(report, time.Second)
	report.Equal = false
	p.history.wait()
	p.history.wait()

	runs := historyNames(t, p, "runs")
	if len(runs) != 1 {
		t.Fatalf("run history = %v, want one event", runs)
	}
	var h RunHistory
	if err := readJSON(filepath.Join(p.Store, "history", "runs", runs[0]), &h); err != nil || !h.OK || len(h.Warnings) != 1 || h.Warnings[0] != "first" {
		t.Fatalf("run history holds a later state: %+v %v", h, err)
	}
	comparisons := historyNames(t, p, "comparisons")
	if len(comparisons) != 1 {
		t.Fatalf("comparison history = %v, want one event", comparisons)
	}
	var c ComparisonHistory
	if err := readJSON(filepath.Join(p.Store, "history", "comparisons", comparisons[0]), &c); err != nil || !c.Equal || c.Report == nil || !c.Report.Equal {
		t.Fatalf("comparison history holds a later state: %+v %v", c, err)
	}
	if len(r.Warnings) != 1 || len(report.Warnings) != 0 {
		t.Fatalf("successful history writes added warnings: %v %v", r.Warnings, report.Warnings)
	}
}

func TestDeferredHistoryFailureWarnsLikeAnImmediateOne(t *testing.T) {
	blocked := func(t *testing.T) string {
		store := t.TempDir()
		if err := os.WriteFile(filepath.Join(store, "history"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return store
	}
	immediate := &Project{Store: blocked(t)}
	want := immediate.recordRun(&RunResult{Fork: "a", Run: 1})
	if want == nil {
		t.Fatal("history was written through a file named history")
	}
	plain := &diff.Report{A: "a", B: "b"}
	immediate.saveComparison(plain, time.Second)
	if len(plain.Warnings) != 1 {
		t.Fatalf("immediate comparison warnings = %v", plain.Warnings)
	}

	p := &Project{Store: blocked(t), history: &historyWrites{}}
	dir := t.TempDir()
	r := &RunResult{Fork: "a", Run: 1, Dir: dir, Warnings: []string{"before"}}
	if err := p.recordRun(r); err != nil {
		t.Fatalf("a deferred write reported %v before it was waited for", err)
	}
	r.Warnings = append(r.Warnings, "after")
	if err := writeJSON(filepath.Join(dir, "run.json"), r); err != nil {
		t.Fatal(err)
	}
	unsaved := &RunResult{Fork: "b", Run: 1, Dir: t.TempDir()}
	if err := p.recordRun(unsaved); err != nil {
		t.Fatal(err)
	}
	first, second := &diff.Report{A: "a", B: "b"}, &diff.Report{A: "c", B: "d", Warnings: []string{"kept"}}
	p.saveComparison(first, time.Second)
	p.saveComparison(second, time.Second)
	p.history.wait()

	if got := []string{"before", runHistoryWarning(want), "after"}; !slices.Equal(r.Warnings, got) {
		t.Fatalf("run warnings = %q, want %q", r.Warnings, got)
	}
	var saved RunResult
	if err := readJSON(filepath.Join(dir, "run.json"), &saved); err != nil || !slices.Equal(saved.Warnings, r.Warnings) {
		t.Fatalf("run.json warnings = %q (%v), want %q", saved.Warnings, err, r.Warnings)
	}
	if _, err := os.Stat(filepath.Join(unsaved.Dir, "run.json")); !os.IsNotExist(err) {
		t.Fatalf("a failed history write created run.json for a run that had none: %v", err)
	}
	if len(unsaved.Warnings) != 1 || unsaved.Warnings[0] != runHistoryWarning(want) {
		t.Fatalf("second run warnings = %q", unsaved.Warnings)
	}
	if !slices.Equal(first.Warnings, plain.Warnings) {
		t.Fatalf("deferred comparison warnings = %q, immediate = %q", first.Warnings, plain.Warnings)
	}
	if got := append([]string{"kept"}, plain.Warnings...); !slices.Equal(second.Warnings, got) {
		t.Fatalf("second comparison warnings = %q, want %q", second.Warnings, got)
	}
}
