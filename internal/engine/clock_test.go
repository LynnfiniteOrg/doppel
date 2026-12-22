package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/diff"
)

func TestClockDrift(t *testing.T) {
	run := func(ticks int64, step time.Duration, ok bool) *RunResult {
		return &RunResult{OK: ok, ticks: ticks, step: step}
	}
	for _, tc := range []struct {
		name string
		s    ScenarioCheckResult
		want string
	}{
		{"branch made one more", ScenarioCheckResult{Changed: true, Base: run(3, time.Second, true), Branch: run(4, time.Second, true)}, "moved the clock 1 more time in branch than in base"},
		{"base made two more", ScenarioCheckResult{Changed: true, Base: run(5, time.Second, true), Branch: run(3, time.Second, true)}, "moved the clock 2 more times in base than in branch"},
		{"different steps", ScenarioCheckResult{Changed: true, Base: run(3, time.Second, true), Branch: run(0, 0, true)}, "clock_step is 1s in base and 0s in branch"},
		{"approved", ScenarioCheckResult{Changed: true, Expectations: &diff.ExpectationResult{AsExpected: true}, Base: run(3, time.Second, true), Branch: run(4, time.Second, true)}, ""},
		{"same number", ScenarioCheckResult{Changed: true, Base: run(3, time.Second, true), Branch: run(3, time.Second, true)}, ""},
		{"nothing differed", ScenarioCheckResult{Base: run(3, time.Second, true), Branch: run(4, time.Second, true)}, ""},
		{"a run failed", ScenarioCheckResult{Changed: true, Base: run(3, time.Second, true), Branch: run(1, time.Second, false)}, ""},
	} {
		got := clockDrift(&tc.s)
		if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestRunClockKeepsTheCheckoutsOwnStart(t *testing.T) {
	snap := SnapshotMeta{Clock: "2026-01-05T09:00:00Z", ClockEnd: "2026-01-05T09:00:03.000Z"}
	got, err := runClockBase(&config.Config{Clock: "2026-07-01T00:00:00Z"}, snap, &ForkMeta{Path: t.TempDir()})
	if want := time.Date(2026, 7, 1, 0, 0, 3, 0, time.UTC); err != nil || !got.Equal(want) {
		t.Fatalf("got %v %v, want %v", got, err, want)
	}
}
