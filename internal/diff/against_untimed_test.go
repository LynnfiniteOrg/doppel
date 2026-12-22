package diff

import (
	"fmt"
	"math/rand"
	"slices"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type plannedRequest struct {
	name    string
	answers []string
	call    func(rng *rand.Rand, answer string) record.Call
}

func plannedRequests() []plannedRequest {
	id := func(rng *rand.Rand) string { return fmt.Sprint(100000 + rng.Intn(900000)) }
	events := func(answer string) (out []string) {
		for _, c := range answer {
			out = append(out, map[rune]string{'a': "ready", 'b': "denied", 'c': "ok"}[c])
		}
		return out
	}
	return []plannedRequest{
		{"user", []string{"detail"}, func(rng *rand.Rand, answer string) record.Call {
			return assetCall("GET", "/user/"+id(rng), 200, answer)
		}},
		{"file one", []string{"one"}, func(_ *rand.Rand, answer string) record.Call { return assetCall("GET", "/files/one.js", 200, answer) }},
		{"file two", []string{"two"}, func(_ *rand.Rand, answer string) record.Call { return assetCall("GET", "/files/two.css", 200, answer) }},
		{"me", []string{"alice", "bob", "carol"}, func(_ *rand.Rand, answer string) record.Call { return assetCall("GET", "/me", 200, answer) }},
		{"save", []string{"first", "second"}, func(rng *rand.Rand, answer string) record.Call {
			c := assetCall("POST", "/save", 200, answer)
			c.Request = map[string]any{"csrf": id(rng), "kind": "note"}
			return c
		}},
		{"status", []string{"ok", "ok", "busy"}, func(rng *rand.Rand, answer string) record.Call {
			return assetCall("GET", "/status", 200, map[string]any{"state": answer, "trace": id(rng)})
		}},
		{"poll", []string{"a", "b", "ac", "ab", "c"}, func(rng *rand.Rand, answer string) record.Call {
			body := ""
			for i, event := range events(answer) {
				if i > 0 {
					body += "\x1e"
				}
				body += fmt.Sprintf("42[%q,1]", event)
			}
			return eioCall("GET", "4", id(rng), "", nil, 200, nil, body)
		}},
		{"stream", []string{"a", "b", "ac", "ab", "c"}, func(rng *rand.Rand, answer string) record.Call {
			body := ": " + id(rng) + "\n\n"
			for _, event := range events(answer) {
				body += "event: " + event + "\ndata: 1\n\n"
			}
			return sseCall("/events", 200, body, true)
		}},
	}
}

func TestTimingOnlyForgivesTheOrderOfDifferentRequests(t *testing.T) {
	requests := plannedRequests()
	var trials, forgiven, reported int
	bad := map[string]int{}
	for seed := range int64(4000) {
		rng := rand.New(rand.NewSource(seed))
		answers := map[int][]string{}
		var plan []int
		for range 2 + rng.Intn(4) {
			k := rng.Intn(len(requests))
			plan = append(plan, k)
			answers[k] = append(answers[k], requests[k].answers[rng.Intn(len(requests[k].answers))])
		}
		changed := map[int][]string{}
		for k, list := range answers {
			changed[k] = slices.Clone(list)
			if rng.Intn(3) == 0 {
				rng.Shuffle(len(list), func(i, j int) { changed[k][i], changed[k][j] = changed[k][j], changed[k][i] })
			} else if rng.Intn(4) == 0 {
				changed[k][rng.Intn(len(list))] = requests[k].answers[rng.Intn(len(requests[k].answers))]
			}
		}
		run := func(answers map[int][]string) (timed, untimed *Side) {
			order := slices.Clone(plan)
			rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
			marks := rng.Perm(2 * len(order))
			timed, untimed = &Side{}, &Side{}
			next := map[int]int{}
			spans := make([][2]int, len(order))
			for i := range order {
				spans[i] = [2]int{min(marks[2*i], marks[2*i+1]), max(marks[2*i], marks[2*i+1])}
			}
			slices.SortFunc(spans, func(x, y [2]int) int { return x[1] - y[1] })
			for i, k := range order {
				c := requests[k].call(rng, answers[k][next[k]])
				next[k]++
				untimed.Calls = append(untimed.Calls, c)
				c.Span = newSpan(spans[i])
				timed.Calls = append(timed.Calls, c)
			}
			return timed, untimed
		}
		a, plainA := run(answers)
		b, plainB := run(changed)
		c, plainC := run(answers)
		for _, control := range []bool{true, false} {
			if !control {
				c, plainC = nil, nil
			}
			trials++
			now, before := Compare(a, b, c), Compare(plainA, plainB, plainC)
			same := true
			for k := range answers {
				same = same && slices.Equal(answers[k], changed[k])
			}
			switch {
			case before.Equal && !now.Equal:
				bad["new false alarm"]++
				if bad["new false alarm"] < 3 {
					t.Errorf("seed %d, control %v: new false alarm: %+v\nnoise %q\n%s\n%s\n%v %v", seed, control, now.Responses, now.Noise, spanText(a), spanText(b), answers, changed)
				}
			case now.Equal && !before.Equal && !same:
				bad["hidden change"]++
				if bad["hidden change"] < 3 {
					t.Errorf("seed %d, control %v: hidden change\n%s\n%s\n%v %v", seed, control, spanText(a), spanText(b), answers, changed)
				}
			case now.Equal && !before.Equal:
				forgiven++
			case !now.Equal:
				reported++
			}
		}
	}
	if forgiven == 0 || reported == 0 {
		t.Fatal("the test needs both kinds")
	}
	t.Logf("%d trials, %d forgiven, %d reported, %v", trials, forgiven, reported, bad)
}

func newSpan(s [2]int) *record.Span { return &record.Span{Start: s[0], Finish: s[1]} }
