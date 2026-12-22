package engine

import (
	"strings"
	"testing"
	"time"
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
		{"branch made one more", ScenarioCheckResult{Changed: true, Base: run(3, time.Second, true), Branch: run(4, time.Second, true)}, "branch handled 1 more request than base"},
		{"base made two more", ScenarioCheckResult{Changed: true, Base: run(5, time.Second, true), Branch: run(3, time.Second, true)}, "base handled 2 more requests than branch"},
		{"different steps", ScenarioCheckResult{Changed: true, Base: run(3, time.Second, true), Branch: run(0, 0, true)}, "clock_step is 1s in base and 0s in branch"},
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
