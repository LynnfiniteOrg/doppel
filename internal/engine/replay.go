package engine

import (
	"fmt"
	"slices"
	"strings"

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

func replayGap(s *ScenarioCheckResult, snapshot string) string {
	var requests, sides []string
	for _, side := range []struct {
		name string
		run  *RunResult
	}{{"base", s.Base}, {"branch", s.Branch}} {
		if side.run == nil || len(side.run.unmatched) == 0 {
			continue
		}
		sides = append(sides, side.name)
		for _, u := range side.run.unmatched {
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
	return fmt.Sprintf("scenario %q: no recorded reply matched %s, so the app got a 502 in %s. Send this request in the seed and rebuild with snapshot %s --replace --record. If its URL or body contains the current time, set \"clock_step\": \"0s\" first.", s.Name, first, strings.Join(sides, " and "), snapshot)
}
