package engine

import (
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestReplayGap(t *testing.T) {
	missed := map[string]any{"error": "unmatched_http_request"}
	calls := []record.Call{
		{Service: "http.quotes", Kind: record.Request, Method: "POST", Path: "/quote", Status: 502, Response: missed},
		{Service: "http.quotes", Kind: record.Request, Method: "GET", Path: "/ok", Status: 200, Response: map[string]any{"price": 5}},
		{Service: "http.quotes", Kind: record.Request, Method: "GET", Path: "/down", Status: 502, Response: map[string]any{"error": "busy"}},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/proxied", Status: 502, Response: missed},
	}
	run := &RunResult{unmatched: unmatchedReplays(calls)}
	got := replayGap(&ScenarioCheckResult{Name: "default", Base: run, Branch: run}, "beta")
	if !strings.Contains(got, "matched POST /quote to http.quotes, so the app got a 502 in base and branch.") || !strings.Contains(got, "snapshot beta --replace --record") {
		t.Errorf("want the one unmatched request, named once: %q", got)
	}
	if got := replayGap(&ScenarioCheckResult{Base: &RunResult{}, Branch: run}, "beta"); !strings.Contains(got, "502 in branch.") {
		t.Errorf("want only the branch named: %q", got)
	}
	if got := replayGap(&ScenarioCheckResult{Base: &RunResult{}, Branch: nil}, "beta"); got != "" {
		t.Errorf("nothing unmatched: %q", got)
	}

	still := &ScenarioCheckResult{Name: "default", Base: &RunResult{}, Branch: &RunResult{}, StillClock: &StillClock{Compared: true, Base: run, Branch: run}}
	if got := stillReplayGap(still, "beta"); !strings.HasPrefix(got, "with the clock standing still, ") || still.StillClock.Compared {
		t.Errorf("a miss only while the clock stands still leaves same-second bugs untested: %q %+v", got, still.StillClock)
	}
	known := &ScenarioCheckResult{Base: run, Branch: run, StillClock: &StillClock{Compared: true, Base: run, Branch: run}}
	if got := stillReplayGap(known, "beta"); got != "" || !known.StillClock.Compared {
		t.Errorf("the normal runs already report this miss: %q", got)
	}
}
