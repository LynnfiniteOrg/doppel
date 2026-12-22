package engine

import (
	"fmt"
	"slices"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/httpfake"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func unmatchedReplays(calls []record.Call) []string {
	var out []string
	for _, c := range calls {
		if httpfake.Unmatched(c) {
			out = append(out, fmt.Sprintf("%s %s to %s", c.Method, c.Path, c.Service))
		}
	}
	return out
}

func replayGap(s *ScenarioCheckResult) string {
	var requests []string
	for _, r := range []*RunResult{s.Base, s.Branch} {
		if r == nil {
			continue
		}
		for _, u := range r.unmatched {
			if !slices.Contains(requests, u) {
				requests = append(requests, u)
			}
		}
	}
	if len(requests) == 0 {
		return ""
	}
	first := requests[0]
	if n := len(requests) - 1; n > 0 {
		first = fmt.Sprintf("%s and %d more", first, n)
	}
	return fmt.Sprintf("scenario %q: no recorded reply matched %s, so the app got a 502. Send this request in the seed and rebuild with snapshot --replace --record. If the request contains the current time, set \"clock_step\": \"0s\" first.", s.Name, first)
}
