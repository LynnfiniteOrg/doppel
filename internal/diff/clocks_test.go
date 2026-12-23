package diff

import (
	"strings"
	"testing"
)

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
	kept := Repeated([]*Report{fresh, report(response("/total", 200, 410)), report(response("/total", 200, 409))}, moving)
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
	saved := report(response("/total", 200, 409), response("/list", 200, 500))
	loose.addSaved("", saved.Findings())
	if got := loose.Match(moving, nil); got.AsExpected || len(got.Unexpected) != 1 {
		t.Fatalf("approving a difference seen as time moves must not approve one seen inside a second: %+v", got)
	}
}

func TestStillClockFindingsCompareValues(t *testing.T) {
	t.Parallel()
	call := func(fields ...Field) *Report {
		side := map[string]any{"method": "GET", "path": "/total"}
		r := &Report{Responses: []ItemDiff{{Change: "changed", A: side, B: side, Fields: fields}}}
		r.finish()
		return r
	}
	mail := func(to string) *Report {
		r := &Report{Emails: []ItemDiff{{Change: "only_in_b", B: map[string]any{"to": []any{to}, "subject": "Hi"}}}}
		r.finish()
		return r
	}
	user := Field{Path: "response.user", A: "bob", B: "BOB"}
	wrong := Field{Path: "response.user", A: "bob", B: "ANN"}
	at := func(s string) Field { return Field{Path: "response.at", A: "2025-04-01T00:00:00.000Z", B: s} }

	id := func(n string) string { return strings.Repeat(n, 32) }
	ids := func(a, b string) Field { return Field{Path: "response.id", A: id(a), B: id(b)} }
	mails := func(n int) *Report {
		r := mail("ann@example.test")
		for range n - 1 {
			r.Emails = append(r.Emails, r.Emails[0])
		}
		r.finish()
		return r
	}

	for name, tc := range map[string]struct {
		still, moving *Report
		fields        int
	}{
		"same change":              {call(user), call(user), 0},
		"another value":            {call(wrong), call(user), 1},
		"one more field":           {call(user, Field{Path: "status", A: 200, B: 409}), call(user), 1},
		"only the time is new":     {call(at("2025-04-01T00:00:01.000Z")), call(at("2025-04-01T00:00:09.000Z")), 0},
		"random ids":               {call(ids("a", "b")), call(ids("c", "d")), 0},
		"another record's id":      {call(ids("a", "b")), call(ids("a", "d")), 1},
		"one more of the same":     {mails(3), mails(2), 1},
		"email to someone else":    {mail("ann@example.test"), mail("bob@example.test"), 1},
		"email to the same reader": {mail("ann@example.test"), mail("ann@example.test"), 0},
	} {
		got := tc.still.Beyond(tc.moving)
		n := len(got.Emails)
		for _, d := range got.Responses {
			n += len(d.Fields)
		}
		if n != tc.fields || got.Equal != (tc.fields == 0) {
			t.Errorf("%s: want %d left, got %+v", name, tc.fields, got)
		}
	}

	other := Field{Path: "response.user", A: "bob", B: "CAT"}
	if got := Repeated([]*Report{call(wrong), call(other)}, call(user)); !got.Equal {
		t.Errorf("a value that varies between runs is not settled: %+v", got)
	}
	if got := Repeated([]*Report{call(wrong), call(wrong)}, call(user)); len(got.Responses) != 1 {
		t.Errorf("the same new value in every run is a change: %+v", got)
	}
}
