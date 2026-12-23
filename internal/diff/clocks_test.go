package diff

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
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

	fresh, _ := first.Against(moving)
	if len(fresh.Responses) != 2 || fresh.Equal || len(first.Responses) != 3 {
		t.Fatalf("want only what the moving clock missed: %+v", fresh)
	}
	kept := Confirmed([]*Report{fresh, report(response("/total", 200, 410)), report(response("/total", 200, 409))}, nil, []*Report{moving})
	if len(kept.Responses) != 1 || itemSideMap(kept.Responses[0])["path"] != "/total" {
		t.Fatalf("want only the difference every comparison has: %+v", kept)
	}
	if rest, _ := fresh.Unsettled(kept, nil, []*Report{moving}); len(rest.Responses) != 1 || itemSideMap(rest.Responses[0])["path"] != "/race" {
		t.Fatalf("want only the endpoint nothing else covers: %+v", rest)
	}
	if none, _ := moving.Against(first); !none.Equal || none.Summary != nil && len(none.Summary.Top) != 0 {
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
	clock := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	call := func(fields ...Field) *Report {
		side := map[string]any{"method": "GET", "path": "/total"}
		r := &Report{}
		if len(fields) > 0 {
			r.Responses = []ItemDiff{{Change: "changed", A: side, B: side, Fields: fields}}
		}
		r.finish()
		return r.At(clock)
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

	size := func(r *Report) int {
		n := len(r.Emails) + len(r.Files)
		for _, d := range r.Responses {
			n += len(d.Fields)
		}
		return n
	}
	added := func(v any) Field { return Field{Path: "response.added", B: v} }
	const morning = "2026-01-05T09:00:0"

	for name, tc := range map[string]struct {
		still, moving  *Report
		fresh, unclear int
	}{
		"same change":              {call(user), call(user), 0, 0},
		"another value":            {call(wrong), call(user), 1, 0},
		"one more field":           {call(user, Field{Path: "status", A: 200, B: 409}), call(user), 1, 0},
		"one more of the same":     {mails(3), mails(2), 1, 0},
		"email to someone else":    {mail("ann@example.test"), mail("bob@example.test"), 1, 0},
		"email to the same reader": {mail("ann@example.test"), mail("ann@example.test"), 0, 0},
		"another record's id":      {call(ids("a", "b")), call(ids("a", "d")), 1, 0},
		"another numeric id":       {call(count(300000002, 400000001)), call(count(300000001, 400000001), count(300000002, 400000002)), 1, 0},
		"another record's date":    {call(due("2026-02-15", "2026-02-06")), call(due("2026-02-05", "2026-02-06"), due("2026-02-15", "2026-02-16")), 1, 0},
		"another zone":             {call(Field{Path: "response.at", A: 1, B: morning + "1+09:00"}), call(Field{Path: "response.at", A: 1, B: morning + "9+00:00"}), 1, 0},
		"another order number":     {call(count(1000000001, 1000000009)), call(count(1000000001, 1000000002)), 1, 0},
		"another phone number":     {call(count(2125550101, 2125550199)), call(count(2125550101, 2125550102)), 1, 0},
		"another card":             {call(count(4242424242424242, 5105105105105100)), call(count(4242424242424242, 4000000000000002)), 1, 0},
		"new id before a known":    {call(ids("c", "d"), ids("a", "b")), call(ids("a", "b")), 1, 0},

		"later time":             {call(at("2025-04-01T00:00:01.000Z")), call(at("2025-04-01T00:00:09.000Z")), 0, 0},
		"numeric times":          {call(count(1767603601, 1767603606), count(1767603601, 1767603606)), call(count(1767603601, 1767603606), count(1767603602, 1767603607)), 0, 0},
		"times in milliseconds":  {call(count(1, 1767603606000)), call(count(1, 1767603601000)), 0, 0},
		"a login's expiry":       {call(count(1, 1770195606)), call(count(1, 1770195601)), 0, 0},
		"seeded time, then now":  {call(count(1767000000, 1767603601)), call(count(1767000000, 1767603605)), 0, 0},
		"seeded, then US time":   {call(Field{Path: "response.at", A: "never", B: "1/5/2026, 9:00:01 AM"}), call(Field{Path: "response.at", A: "never", B: "1/5/2026, 9:00:07 AM"}), 0, 0},
		"random ids":             {call(ids("a", "b")), call(ids("c", "d")), 0, 1},
		"added token":            {call(added("eyJpYXQiOjF9"), added("eyJpYXQiOjF9")), call(added("eyJpYXQiOjF9"), added("eyJpYXQiOjV9")), 0, 1},
		"added time, much later": {call(added(morning + "1Z")), call(added("2026-01-05T09:11:00Z")), 0, 1},
		"another file":           {file(4), file(3), 0, 1},
	} {
		fresh, unclear := tc.still.Against(tc.moving)
		if size(fresh) != tc.fresh || size(unclear) != tc.unclear || fresh.Equal != (tc.fresh == 0) {
			t.Errorf("%s: want %d new and %d unclear, got %+v and %+v", name, tc.fresh, tc.unclear, fresh, unclear)
		}
	}

	flaky := Field{Path: "response.flaky", A: 1, B: 2}
	list := func(i string) Field { return Field{Path: "response.items[" + i + "].name", A: "a", B: "b"} }
	item := func(i string, a, b int) Field { return Field{Path: "response.items[" + i + "]", A: a, B: b} }
	refused, allowed := Field{Path: "status", A: 429, B: 200}, Field{Path: "status", A: 200, B: 429}
	one := func(r *Report) []*Report { return []*Report{r} }
	for name, tc := range map[string]struct {
		runs, base, known []*Report
		want              int
	}{
		"a field that differs once beside one that always does": {[]*Report{call(user, flaky), call(user)}, nil, nil, 1},
		"another field each time, base steady":                  {[]*Report{call(user), call(flaky)}, nil, nil, 1},
		"another field each time, base varies beside it":        {[]*Report{call(user), call(flaky)}, one(call(allowed)), nil, 0},
		"another field each time beside a change":               {[]*Report{call(user), call(flaky)}, nil, one(call(user)), 0},
		"as many as every run has":                              {[]*Report{mails(3), mails(1)}, nil, nil, 1},
		"another value of a changed field each time":            {[]*Report{call(wrong), call(Field{Path: user.Path, A: "bob", B: "CAT"})}, nil, one(call(user)), 0},
		"the same new value of a changed field":                 {[]*Report{call(wrong), call(wrong)}, nil, one(call(user)), 1},
		"a number that only looks like a time":                  {[]*Report{call(count(1, 1147836361)), call(count(1, 1334020611))}, nil, one(call(count(1, 1321527045))), 0},
		"base varies in that field":                             {[]*Report{call(user), call(user)}, one(call(user)), nil, 0},
		"base varies elsewhere in the reply":                    {[]*Report{call(user), call(user)}, one(call(flaky)), nil, 1},
		"base varies in another item of the list":               {[]*Report{call(list("0")), call(list("0"))}, one(call(list("3"))), nil, 0},
		"base varies only in which request is refused":          {[]*Report{call(refused, refused), call(refused, refused)}, one(call(refused, allowed)), nil, 2},
		"only which request is refused varies":                  {[]*Report{call(refused, allowed), call(refused, allowed)}, one(call(refused, allowed)), nil, 0},
		"another ten-digit id in a list that varies in order":   {[]*Report{call(item("0", 1000000001, 1000000003)), call(item("0", 1000000001, 1000000003))}, one(call(item("0", 1000000001, 1000000002), item("1", 1000000002, 1000000001))), nil, 1},
		"base sends another number of emails":                   {[]*Report{mails(1), mails(1)}, one(mails(1)), nil, 0},
	} {
		if got := Confirmed(tc.runs, tc.base, tc.known); size(got) != tc.want {
			t.Errorf("%s: want %d confirmed, got %+v", name, tc.want, got)
		}
	}

	none := call()
	for name, tc := range map[string]struct {
		fresh       *Report
		base, known []*Report
		want        int
	}{
		"another value of a changed field": {call(wrong), nil, one(call(user)), 1},
		"a field that varies in base":      {call(flaky), one(call(flaky)), nil, 1},
		"a changed field that also varies": {call(wrong), one(call(user)), one(call(user)), 0},
	} {
		if got, unclear := tc.fresh.Unsettled(none, tc.base, tc.known); size(got) != tc.want || size(got)+size(unclear) != size(tc.fresh) {
			t.Errorf("%s: want %d mentioned and the rest unclear, got %+v and %+v", name, tc.want, got, unclear)
		}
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
