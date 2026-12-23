package diff

import "testing"

func TestStillClockFindings(t *testing.T) {
	t.Parallel()
	response := func(path string, a, b any) ItemDiff {
		return ItemDiff{Change: "changed", A: map[string]any{"method": "GET", "path": path}, B: map[string]any{"method": "GET", "path": path}, Fields: []Field{{Path: "status", A: a, B: b}}}
	}
	report := func(items ...ItemDiff) *Report {
		r := &Report{Responses: items}
		r.finish()
		return r
	}
	moving := report(response("/list", 200, 500))
	first := report(response("/list", 200, 500), response("/total", 200, 409), response("/race", 200, 409))

	fresh := first.Beyond(moving)
	if len(fresh.Responses) != 2 || fresh.Equal || len(first.Responses) != 3 {
		t.Fatalf("want only what the moving clock missed: %+v", fresh)
	}
	kept := fresh.InAll([]*Report{report(response("/total", 200, 409)), report(response("/race", 409, 200), response("/total", 200, 409))})
	if len(kept.Responses) != 1 || itemSideMap(kept.Responses[0])["path"] != "/total" {
		t.Fatalf("want only the difference every comparison has: %+v", kept)
	}
	if rest := first.Elsewhere(moving, kept); len(rest.Responses) != 1 || itemSideMap(rest.Responses[0])["path"] != "/race" {
		t.Fatalf("want only the endpoint nothing else covers: %+v", rest)
	}
	if none := moving.Beyond(first); !none.Equal || none.Summary != nil && len(none.Summary.Top) != 0 {
		t.Fatalf("nothing should be left: %+v", none)
	}

	moving.Add(kept, StillClock)
	if len(moving.Responses) != 2 || moving.Responses[0].Clock != "" || moving.Responses[1].Clock != StillClock || kept.Responses[0].Clock != "" {
		t.Fatalf("only the added difference carries the clock: %+v", moving.Responses)
	}
	texts := 0
	for _, item := range moving.Summary.Top {
		if item.Clock == StillClock {
			texts++
		}
	}
	if texts != 1 || len(moving.Summary.Top) != 2 {
		t.Fatalf("the summary keeps the two clocks apart: %+v", moving.Summary)
	}

	loose := &Expectations{}
	saved := report(response("/total", 200, 409))
	loose.addSaved("", saved.Findings())
	if got := loose.Match(moving, nil); got.AsExpected {
		t.Fatalf("approving a difference seen as time moves must not approve one seen inside a second: %+v", got)
	}
}
