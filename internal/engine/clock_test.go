package engine

import (
	"strings"
	"testing"
	"time"
)

func TestClockDrift(t *testing.T) {
	at := func(n int, ok bool) *RunResult {
		return &RunResult{OK: ok, clockEnd: time.Date(2026, 1, 5, 9, 0, n, 0, time.UTC)}
	}
	for _, tc := range []struct {
		name string
		s    ScenarioCheckResult
		step time.Duration
		want string
	}{
		{"branch made one more", ScenarioCheckResult{Changed: true, Base: at(3, true), Branch: at(4, true)}, time.Second, "branch handled 1 more request than base"},
		{"base made two more", ScenarioCheckResult{Changed: true, Base: at(5, true), Branch: at(3, true)}, time.Second, "base handled 2 more requests than branch"},
		{"same number", ScenarioCheckResult{Changed: true, Base: at(3, true), Branch: at(3, true)}, time.Second, ""},
		{"nothing differed", ScenarioCheckResult{Base: at(3, true), Branch: at(4, true)}, time.Second, ""},
		{"a run failed", ScenarioCheckResult{Changed: true, Base: at(3, true), Branch: at(1, false)}, time.Second, ""},
		{"fixed clock", ScenarioCheckResult{Changed: true, Base: at(3, true), Branch: at(3, true)}, 0, ""},
	} {
		got := clockDrift(&tc.s, tc.step)
		if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
