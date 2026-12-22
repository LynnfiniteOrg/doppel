package diff

import (
	"fmt"
	"math/rand"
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

func TestRepeatedRequestsKeepTheirOrderWhenAnswersDiffer(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	side := func(repeats int) *Side {
		marks := rng.Perm(2*repeats + 4)
		var calls []record.Call
		for i := range repeats + 2 {
			start, finish := min(marks[2*i], marks[2*i+1]), max(marks[2*i], marks[2*i+1])
			c := timedCall("GET", "/me", "", start, finish)
			c.Status, c.Headers = 302, map[string]any{"location": fmt.Sprint("/", rng.Intn(2))}
			if i >= repeats {
				c = timedCall("GET", fmt.Sprint("/file", i-repeats), "x", 100+start, 200+finish)
			}
			calls = append(calls, c)
		}
		return finishOrder(calls...)
	}
	answers := func(s *Side) string {
		out := ""
		for _, c := range s.Calls {
			if c.Path == "/me" {
				out += c.Headers["location"].(string)
			}
		}
		return out
	}
	equal := 0
	for trial := range 2000 {
		repeats := 2 + rng.Intn(2)
		a, b := side(repeats), side(repeats)
		same := answers(a) == answers(b)
		if same {
			equal++
		}
		if r := Compare(a, b, nil); r.Equal && !same || SidesEqual(a, b) != r.Equal {
			t.Fatalf("trial %d: equal %v, SidesEqual %v, but the answers were %s and %s", trial, r.Equal, SidesEqual(a, b), answers(a), answers(b))
		} else if !r.Equal && same {
			t.Fatalf("trial %d: the same answers in the same order differ: %+v", trial, r.Responses)
		}
	}
	if equal < 200 || equal > 1800 {
		t.Fatalf("%d of 2000 trials were equal; the test needs both kinds", equal)
	}
}

func TestRepeatedRequestsWithNoisyTokensKeepTheirOrder(t *testing.T) {
	me := func(token, user string, start, finish int) record.Call {
		c := timedCall("POST", "/me", user, start, finish)
		c.Request = map[string]any{"csrf": token}
		return c
	}
	base := finishOrder(me("t1", "alice", 1, 3), me("t2", "bob", 2, 4))
	control := finishOrder(me("t3", "alice", 1, 3), me("t4", "bob", 2, 4))
	swapped := finishOrder(me("t5", "bob", 1, 3), me("t6", "alice", 2, 4))
	if r := Compare(base, swapped, control); r.Equal || len(r.Responses) != 2 || r.Responses[0].Change != "changed" {
		t.Errorf("swapped answers: equal %v, %+v", r.Equal, r.Responses)
	}
	if r := Compare(base, finishOrder(me("t5", "alice", 1, 3), me("t6", "bob", 2, 4)), control); !r.Equal {
		t.Errorf("unchanged answers differ: %+v", r.Responses)
	}
}

func TestDamagedTimingsCompareInRecordedOrder(t *testing.T) {
	one, two := timedCall("GET", "/one", "1", 5, 1), timedCall("GET", "/two", "2", 2, 2)
	other := timedCall("GET", "/one", "1", 1, 9)
	if r := Compare(&Side{Calls: []record.Call{one, two}}, &Side{Calls: []record.Call{two, other}}, nil); r.Equal {
		t.Error("the order was ignored without usable timings")
	}
}

func TestRepeatedRequestsKeepTheWordsAroundNoise(t *testing.T) {
	me := func(first, second string) *Side {
		return finishOrder(timedCall("GET", "/me", "Hello "+first, 1, 3), timedCall("GET", "/me", "Hello "+second, 2, 4))
	}
	base, control := me("Alice 100", "Bob 200"), me("Alice 101", "Bob 201")
	if r := Compare(base, me("Bob 202", "Alice 102"), control); r.Equal {
		t.Errorf("swapped answers passed: noise %q", r.Noise)
	}
	if r := Compare(base, me("Alice 102", "Bob 202"), control); !r.Equal {
		t.Errorf("unchanged answers differ: %+v", r.Responses)
	}
}

func TestRepeatedRequestsThatLearnDifferentNoise(t *testing.T) {
	status := func(unread, others, start, finish int) record.Call {
		c := timedCall("GET", "/status", "", start, finish)
		c.Response = map[string]any{"unread": unread, "alerts": others, "jobs": others}
		return c
	}
	base := finishOrder(status(2, 0, 1, 3), status(2, 0, 2, 4))
	control := finishOrder(status(3, 0, 1, 3), status(2, 1, 2, 4))
	if r := Compare(base, finishOrder(status(2, 0, 2, 3), status(999, 0, 1, 4)), control); r.Equal {
		t.Errorf("a changed counter passed: noise %q", r.Noise)
	}

	poll := func(at int, answer string, start, finish int) record.Call {
		c := timedCall("GET", "/status", answer, start, finish)
		c.Query = map[string]any{"t": at}
		return c
	}
	polls := func(second int) *Side { return finishOrder(poll(1, "ready", 1, 3), poll(second, "busy", 2, 4)) }
	for _, second := range []int{1, 2, 3} {
		if r := Compare(polls(1), polls(second), polls(2)); !r.Equal {
			t.Errorf("t=%d: unchanged polls differ: %+v", second, r.Responses)
		}
	}
}

func TestTimesFromOverlapsAreExplained(t *testing.T) {
	at := func(sec int) time.Time { return time.Date(2026, 1, 5, 9, 0, sec, 0, time.UTC) }
	side := func(saved, first, second, secondStart int) *Side {
		slow, next := timedCall("POST", "/slow", "ok", 1, 4), timedCall("POST", "/next", "ok", secondStart, secondStart+3)
		slow.Span.From, slow.Span.To = at(1), at(first)
		next.Span.From, next.Span.To = at(second), at(second)
		row := map[string]any{"id": 1, "at": at(saved).Format(time.RFC3339)}
		s := finishOrder(slow, next)
		s.Changes = Changes{"seen": &TableChanges{Key: []string{"id"}, Changes: map[string]Change{"1": {Kind: "insert", After: row}}}}
		return s
	}
	const overlapping, afterwards = 2, 5
	inMillis := side(1, 1, 2, afterwards)
	inMillis.Changes["seen"].Changes["1"].After["at"] = at(1).UnixMilli()
	for name, tc := range map[string]struct {
		a, b *Side
		want bool
	}{
		"the same time in another format":       {side(1, 3, 3, overlapping), inMillis, false},
		"nothing overlapped":                    {side(1, 1, 3, afterwards), side(3, 1, 3, afterwards), false},
		"both could save either time":           {side(1, 3, 3, overlapping), side(3, 3, 3, overlapping), true},
		"only one side overlapped":              {side(1, 1, 3, afterwards), side(3, 3, 3, overlapping), true},
		"the clock moved after the first ended": {side(1, 1, 3, overlapping), side(3, 1, 3, afterwards), true},
		"later than any request ended":          {side(1, 3, 3, overlapping), side(9, 3, 3, overlapping), false},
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
