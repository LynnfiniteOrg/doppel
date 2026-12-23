package diff

import (
	"encoding/json"
	"strconv"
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
	if rest := fresh.Unexplained(nil, nil, moving, kept); len(rest.Responses) != 1 || itemSideMap(rest.Responses[0])["path"] != "/race" {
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
		r := &Report{}
		if len(fields) > 0 {
			r.Responses = []ItemDiff{{Change: "changed", A: side, B: side, Fields: fields}}
		}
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
	count := func(a, b int) Field { return Field{Path: "response.id", A: a, B: b} }
	due := func(a, b string) Field { return Field{Path: "response.due", A: a + "T00:00:00Z", B: b + "T00:00:00Z"} }
	file := func(size int64) *Report {
		r := &Report{Files: []FileDiff{{Path: "copy.bin", B: &FileView{Change: "added", Size: size}}}}
		r.finish()
		return r
	}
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
		"numeric times":            {call(count(1767603601, 1767603606), count(1767603601, 1767603606)), call(count(1767603601, 1767603606), count(1767603602, 1767603607)), 0},
		"another numeric id":       {call(count(300000002, 400000001)), call(count(300000001, 400000001), count(300000002, 400000002)), 1},
		"seeded time, then now":    {call(count(1767000000, 1767603601)), call(count(1767000000, 1767603605)), 0},
		"another record's date":    {call(due("2026-02-15", "2026-02-06")), call(due("2026-02-05", "2026-02-06"), due("2026-02-15", "2026-02-16")), 1},
		"new id before a known":    {call(ids("c", "d"), ids("a", "b")), call(ids("a", "b")), 1},
		"another file":             {file(4), file(3), 1},
		"email to someone else":    {mail("ann@example.test"), mail("bob@example.test"), 1},
		"email to the same reader": {mail("ann@example.test"), mail("ann@example.test"), 0},
	} {
		got := tc.still.Beyond(tc.moving)
		n := len(got.Emails) + len(got.Files)
		for _, d := range got.Responses {
			n += len(d.Fields)
		}
		if n != tc.fields || got.Equal != (tc.fields == 0) {
			t.Errorf("%s: want %d left, got %+v", name, tc.fields, got)
		}
	}

	flaky := Field{Path: "response.flaky", A: 1, B: 2}
	if got := Repeated([]*Report{call(user, flaky), call(user)}); len(got.Responses) != 1 || len(got.Responses[0].Fields) != 1 {
		t.Errorf("a field that differs once is not settled by another at the same endpoint: %+v", got)
	}
	if got := Repeated([]*Report{mails(3), mails(1)}); len(got.Emails) != 1 {
		t.Errorf("only as many as every run has are settled: %+v", got)
	}
	if got := call(wrong).Unexplained(nil, nil, call(user), call()); got.Equal {
		t.Errorf("another value for a changed field varied, so it must be mentioned: %+v", got)
	}
	if got := call(wrong).Unexplained(nil, []*Report{call(user)}, call(user), call()); !got.Equal {
		t.Errorf("a changed field that varies in base by itself needs no mention: %+v", got)
	}
	if got := Repeated([]*Report{call(count(1, 1147836361)), call(count(1, 1334020611))}, call(count(1, 1321527045))); !got.Equal {
		t.Errorf("a number that only looks like a time must be the same in every run: %+v", got)
	}
	if got := Repeated([]*Report{call(user), call(flaky)}); got.Equal {
		t.Errorf("an endpoint that differs every time is a change, whichever field shows it: %+v", got)
	}
	if got := call(user, flaky).Unexplained(nil, nil, call(user), call()); got.Equal {
		t.Errorf("a known change at an endpoint must not hide another field that varied: %+v", got)
	}

	if got := call(user, flaky).Unexplained([]*Report{call(user)}, nil, call(), call()); !got.Equal {
		t.Errorf("an endpoint the control explained is already known to vary: %+v", got)
	}

	other := Field{Path: "response.user", A: "bob", B: "CAT"}
	if got := Repeated([]*Report{call(wrong), call(other)}, call(user)); !got.Equal {
		t.Errorf("a value that varies between runs is not settled: %+v", got)
	}
	if got := Repeated([]*Report{call(wrong), call(wrong)}, call(user)); len(got.Responses) != 1 {
		t.Errorf("the same new value in every run is a change: %+v", got)
	}
}

func TestHandWrittenRulesMatchOneClock(t *testing.T) {
	t.Parallel()
	report := func(clock string) *Report {
		r := &Report{
			Database:  []RowDiff{{Table: "notes", Key: map[string]any{"id": 1}, B: &ChangeView{Kind: "insert", Row: map[string]any{"id": 1}}, Clock: clock}},
			Files:     []FileDiff{{Path: "a.txt", B: &FileView{Change: "added", Size: 1, SHA256: strings.Repeat("a", 64)}, Clock: clock}},
			Responses: []ItemDiff{{Change: "only_in_b", B: map[string]any{"method": "GET", "path": "/a"}, Clock: clock}},
		}
		r.finish()
		return r
	}
	outcome := func(clock string) *Finding {
		if clock == StillClock {
			return StillClockDifference(true, 0, false, 3)
		}
		return ScenarioDifference(true, 0, false, 3)
	}
	for _, ruled := range []string{"", StillClock} {
		findings := append(report(ruled).Findings(), *outcome(ruled))
		rules := make([]map[string]any, len(findings))
		for i, f := range findings {
			if _, ok := f.Difference["a"]; !ok {
				f.Difference["a"] = nil
			}
			rules[i] = map[string]any{"id": strconv.Itoa(i), "section": f.Section, "match": f.Difference}
		}
		data, err := json.Marshal(map[string]any{"expect": rules})
		if err != nil {
			t.Fatal(err)
		}
		e, err := ParseExpectations(data)
		if err != nil {
			t.Fatal(err)
		}
		for _, found := range []string{"", StillClock} {
			if got := e.Match(report(found), outcome(found)); got.AsExpected != (ruled == found) || ruled != found && len(got.Unexpected) != len(findings) {
				t.Errorf("rules for clock %q, findings from clock %q: %+v", ruled, found, got)
			}
		}
	}
	if _, err := ParseExpectations([]byte(`{"expect":[{"id":"x","section":"files","match":{"path":"a","a":null,"b":{"change":"added","size":1,"sha256":""},"clock":"bogus"}}]}`)); err == nil || !strings.Contains(err.Error(), "clock must be") {
		t.Errorf("an unknown clock should be refused: %v", err)
	}
}
