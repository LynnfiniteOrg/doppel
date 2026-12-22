package diff

import (
	"fmt"
	"math/rand"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func timedCall(method, path, body string, start, finish int) record.Call {
	c := call("app", record.Response, method, path, nil, body)
	c.Status, c.Span = 200, &record.Span{Start: start, Finish: finish}
	return c
}

func finishOrder(calls ...record.Call) *Side {
	slices.SortFunc(calls, func(x, y record.Call) int { return x.Span.Finish - y.Span.Finish })
	return &Side{Calls: calls}
}

func TestOverlappingResponsesCanFinishInAnyOrder(t *testing.T) {
	js := func(start, finish int) record.Call { return timedCall("GET", "/a.js", "a", start, finish) }
	post := func(start, finish int) record.Call { return timedCall("POST", "/save", "ok", start, finish) }
	api := func(start, finish int) record.Call { return timedCall("GET", "/api", "[]", start, finish) }
	base := finishOrder(js(1, 4), post(2, 5), api(3, 6))
	for name, tc := range map[string]struct {
		b     *Side
		equal bool
	}{
		"other finish order":              {finishOrder(js(1, 6), post(2, 5), api(3, 4)), true},
		"one after another":               {finishOrder(js(5, 6), post(3, 4), api(1, 2)), true},
		"changed body":                    {finishOrder(js(1, 6), post(2, 5), timedCall("GET", "/api", "[1]", 3, 4)), false},
		"missing request":                 {finishOrder(js(1, 6), post(2, 5)), false},
		"extra request":                   {finishOrder(js(1, 6), post(2, 5), api(3, 4), api(7, 8)), false},
		"extra request between the other": {finishOrder(js(1, 8), post(2, 5), api(3, 4), timedCall("GET", "/bad", "no", 6, 7)), false},
	} {
		for _, control := range []*Side{nil, base} {
			got := Compare(base, tc.b, control)
			if got.Equal != tc.equal || !tc.equal && len(got.Responses) != 1 {
				t.Errorf("%s: equal %v, responses %+v", name, got.Equal, got.Responses)
			}
			if swapped := Compare(tc.b, base, nil); swapped.Equal != tc.equal {
				t.Errorf("%s, sides swapped: equal %v", name, swapped.Equal)
			}
		}
	}
}

func TestStrictlyReversedResponsesStillDiffer(t *testing.T) {
	first, second := timedCall("POST", "/one", "1", 1, 2), timedCall("POST", "/two", "2", 3, 4)
	a := finishOrder(first, second, timedCall("GET", "/poll", "p", 0, 5))
	first.Span, second.Span = &record.Span{Start: 3, Finish: 4}, &record.Span{Start: 1, Finish: 2}
	b := finishOrder(second, first, timedCall("GET", "/poll", "p", 0, 5))
	if r := Compare(a, b, nil); r.Equal || len(r.Responses) != 2 {
		t.Fatalf("a long poll around them hid two reversed requests: %+v", r.Responses)
	}
}

func TestAnyTwoTimingsOfTheSameRequestsMatch(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	run := func(batches [][]string) *Side {
		var calls []record.Call
		mark := 0
		for _, batch := range batches {
			events := make([]int, 0, 2*len(batch))
			for i := range batch {
				events = append(events, i, i)
			}
			rng.Shuffle(len(events), func(i, j int) { events[i], events[j] = events[j], events[i] })
			start := map[int]int{}
			for _, i := range events {
				mark++
				if s, open := start[i]; open {
					calls = append(calls, timedCall("GET", batch[i], batch[i], s, mark))
				} else {
					start[i] = mark
				}
			}
		}
		return finishOrder(calls...)
	}
	spans := func(s *Side) map[string]*record.Span {
		out := map[string]*record.Span{}
		for _, c := range s.Calls {
			out[c.Path] = c.Span
		}
		return out
	}
	for trial := range 400 {
		var batches [][]string
		for i := range 1 + rng.Intn(4) {
			var batch []string
			for j := range 1 + rng.Intn(5) {
				batch = append(batch, fmt.Sprintf("/b%d/f%d", i, j))
			}
			batches = append(batches, batch)
		}
		a, b := run(batches), run(batches)
		inA, inB := spans(a), spans(b)
		reversed := false
		for x := range inA {
			for y := range inA {
				reversed = reversed || inA[x].Finish < inA[y].Start && inB[y].Finish < inB[x].Start
			}
		}
		if Compare(a, b, nil).Equal == reversed {
			t.Fatalf("trial %d: reversed %v\n%+v\n%+v", trial, reversed, a.Calls, b.Calls)
		}
	}
}

func TestRepeatedRequestsMatchWhenAnyPairingFits(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	side := func(names []string) *Side {
		marks := rng.Perm(2 * len(names))
		var calls []record.Call
		for i, name := range names {
			start, finish := min(marks[2*i], marks[2*i+1]), max(marks[2*i], marks[2*i+1])
			calls = append(calls, timedCall("GET", name, name, start, finish))
		}
		return finishOrder(calls...)
	}
	var fits func(a, b []record.Call, partner []int) bool
	fits = func(a, b []record.Call, partner []int) bool {
		i := len(partner)
		if i == len(a) {
			return true
		}
		for j := range b {
			ok := a[i].Path == b[j].Path && !slices.Contains(partner, j)
			for k, l := range partner {
				x, y, u, v := a[k].Span, a[i].Span, b[l].Span, b[j].Span
				ok = ok && !(x.Finish < y.Start && v.Finish < u.Start) && !(y.Finish < x.Start && u.Finish < v.Start)
			}
			if ok && fits(a, b, append(partner, j)) {
				return true
			}
		}
		return false
	}
	equal := 0
	for trial := range 3000 {
		names := []string{"/poll", "/poll", "/poll", "/a", "/b", "/a"}[:3+rng.Intn(4)]
		a, b := side(names), side(names)
		want := fits(a.Calls, b.Calls, nil)
		if want {
			equal++
		}
		if r := Compare(a, b, nil); r.Equal != want || SidesEqual(a, b) != want {
			t.Fatalf("trial %d: equal %v, SidesEqual %v, want %v\n%+v\n%+v", trial, r.Equal, SidesEqual(a, b), want, spanText(a), spanText(b))
		}
	}
	if equal < 300 || equal > 2900 {
		t.Fatalf("%d of 3000 trials were equal; the test needs both kinds", equal)
	}
}

func spanText(s *Side) string {
	var b strings.Builder
	for _, c := range s.Calls {
		fmt.Fprintf(&b, "%s %d-%d  ", c.Path, c.Span.Start, c.Span.Finish)
	}
	return b.String()
}

func TestOverlappingRequestsKeepTheirSender(t *testing.T) {
	get := func(header, value, body string, start, finish int) record.Call {
		c := timedCall("GET", "/me", body, start, finish)
		c.Traffic = &record.Traffic{Path: "/me", Headers: http.Header{header: {value}}}
		return c
	}
	for _, tc := range []struct{ name, header, alice, bob string }{
		{"cookie", "Cookie", "sid=alice", "sid=bob"},
		{"api key", "X-Api-Key", "sid=alice", "sid=bob"},
		{"cookie that differs between runs", "Cookie", "sid=91", "sid=92"},
	} {
		alice := func(body string, start, finish int) record.Call { return get(tc.header, tc.alice, body, start, finish) }
		bob := func(body string, start, finish int) record.Call { return get(tc.header, tc.bob, body, start, finish) }
		a := finishOrder(get(tc.header, "sid=alice", "alice", 1, 3), get(tc.header, "sid=bob", "bob", 2, 4))
		if r := Compare(a, finishOrder(alice("alice", 1, 4), bob("bob", 2, 3)), nil); !r.Equal {
			t.Errorf("%s: another finish order differs: %+v", tc.name, r.Responses)
		}
		crossed := map[string]*Side{"another order": finishOrder(alice("bob", 1, 3), bob("alice", 2, 4))}
		if tc.alice == "sid=alice" {
			crossed["the same order"] = finishOrder(alice("bob", 1, 4), bob("alice", 2, 3))
		}
		for order, b := range crossed {
			if Compare(a, b, nil).Equal || Compare(a, b, a).Equal || SidesEqual(a, b) {
				t.Errorf("%s: each user got the other's response in %s, and it matched", tc.name, order)
			}
		}
	}
	if a, b := finishOrder(get("X-Request-Id", "1", "1", 1, 3), get("X-Request-Id", "2", "2", 2, 4)), finishOrder(get("X-Request-Id", "2", "1", 1, 3), get("X-Request-Id", "1", "2", 2, 4)); !Compare(a, b, nil).Equal {
		t.Error("a request id is not a user")
	}
}

func TestTimesFromOverlapsAreExplained(t *testing.T) {
	at := func(sec int) time.Time { return time.Date(2026, 1, 5, 9, 0, sec, 0, time.UTC) }
	side := func(saved, to int) *Side {
		c := timedCall("POST", "/slow", "ok", 1, 2)
		c.Span.From, c.Span.To = at(1), at(to)
		row := map[string]any{"id": 1, "at": at(saved).Format(time.RFC3339)}
		return &Side{Calls: []record.Call{c}, Changes: Changes{"seen": &TableChanges{Key: []string{"id"}, Changes: map[string]Change{"1": {Kind: "insert", After: row}}}}}
	}
	for name, tc := range map[string]struct {
		a, b *Side
		want bool
	}{
		"both could save either time":  {side(1, 3), side(3, 3), true},
		"only one side stayed open":    {side(1, 1), side(3, 3), true},
		"later than any request ended": {side(1, 3), side(9, 3), false},
	} {
		r := Compare(tc.a, tc.b, nil)
		if r.Equal || strings.Contains(strings.Join(r.Warnings, "\n"), "possible timing difference: 1 row in seen") != tc.want {
			t.Errorf("%s: equal %v, warnings %q", name, r.Equal, r.Warnings)
		}
	}
}

func BenchmarkOverlappingResponses(b *testing.B) {
	side := func(seed int64) *Side {
		rng := rand.New(rand.NewSource(seed))
		var calls []record.Call
		for i := range 2000 {
			start := i / 20 * 100
			calls = append(calls, timedCall("GET", fmt.Sprintf("/f%d.js", i), "x", start+rng.Intn(40), start+40+rng.Intn(59)))
		}
		return finishOrder(calls...)
	}
	x, y := side(1), side(2)
	for b.Loop() {
		if !Compare(x, y, nil).Equal {
			b.Fatal("overlapping responses differ")
		}
	}
}
