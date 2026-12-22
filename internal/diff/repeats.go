package diff

import (
	"maps"
	"slices"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

var (
	requestFields  = []string{"method", "path", "query", "request", "protocol", "namespace"}
	responseFields = []string{"status", "response", "headers"}
)

func inRequest(item map[string]any, field string) bool {
	if item["protocol"] == "socketio" && item["method"] == "POST" {
		return !slices.Contains(responseFields, field)
	}
	return slices.Contains(requestFields, field)
}

type repeats struct {
	sides [2][]*entry
	first string
	mixed bool
}

func numberRepeats(a, b []*entry) {
	noise := map[string]map[string]bool{}
	for _, x := range a {
		if len(x.noise) > 0 {
			if noise[x.group] == nil {
				noise[x.group] = map[string]bool{}
			}
			maps.Copy(noise[x.group], x.noise)
		}
	}
	groups := map[string]*repeats{}
	for side, entries := range [2][]*entry{a, b} {
		for _, e := range entries {
			e.turn = 0
			response := maps.Clone(e.value)
			maps.DeleteFunc(response, func(field string, _ any) bool { return inRequest(e.value, field) })
			request := maps.Clone(maskedValue(e, &entry{noise: noise[e.group]}))
			maps.DeleteFunc(request, func(field string, _ any) bool { return !inRequest(e.value, field) })
			key, got := e.group+" "+canonical(request), canonical(response)
			g := groups[key]
			if g == nil {
				g = &repeats{first: got}
				groups[key] = g
			}
			g.sides[side] = append(g.sides[side], e)
			g.mixed = g.mixed || got != g.first
		}
	}
	for _, g := range groups {
		if !g.mixed || !anyOverlap(g.sides[0]) && !anyOverlap(g.sides[1]) {
			continue
		}
		for _, entries := range g.sides {
			for i, e := range entries {
				e.turn = i + 1
			}
		}
	}
}

func spansOf(calls []record.Call) []*record.Span {
	out := make([]*record.Span, len(calls))
	for i, c := range calls {
		out[i] = c.Span
	}
	return out
}
