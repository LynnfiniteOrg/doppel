package engine

import (
	"os"
	"path/filepath"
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
