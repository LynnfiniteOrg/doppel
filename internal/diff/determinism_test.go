package diff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func generated(seed int) func() (a, b, c *Side) {
	return func() (a, b, c *Side) {
		rng := rand.New(rand.NewSource(int64(seed)))
		things := genThings(rng, rng.Intn(14))
		rng = rand.New(rand.NewSource(int64(seed) * 7919))
		a = fork(rng, "a", things, seed%5 == 0)
		b = fork(rng, "b", things, true)
		if seed%3 != 0 {
			c = fork(rng, "c", things, seed%7 == 0)
		}
		return a, b, c
	}
}

func sameEveryTime(t *testing.T, label string, n int, side func() (a, b, c *Side)) {
	t.Helper()
	var first []byte
	for run := range n {
		a, b, c := side()
		got, err := json.Marshal(Compare(a, b, c))
		if err != nil {
			t.Fatal(err)
		}
		if run == 0 {
			first = got
		} else if !bytes.Equal(got, first) {
			t.Fatalf("%s: run %d gave another report\nfirst: %s\nnow:   %s", label, run+1, first, got)
		}
	}
}

func TestReportsAreDeterministic(t *testing.T) {
	sameEveryTime(t, "seed 1792", 500, generated(1792))
	cases, runs := 3000, 5
	if testing.Short() {
		cases = 300
	}
	for seed := range cases {
		sameEveryTime(t, fmt.Sprintf("seed %d", seed), runs, generated(seed))
	}
	for seed := range 6 {
		rng := rand.New(rand.NewSource(int64(seed)))
		things := genThings(rng, 150)
		sameEveryTime(t, fmt.Sprintf("size seed %d", seed), 20, func() (a, b, c *Side) {
			rng := rand.New(rand.NewSource(int64(seed) * 104729))
			return fork(rng, "a", things, false), fork(rng, "b", things, true), fork(rng, "c", things, false)
		})
	}
}

func tiedEntries() (x, first, second *entry) {
	x = newEntry("k", "g", map[string]any{"a": "abcdefgh", "b": "abc", "c": "abcdefgh"})
	first = newEntry("k", "g", map[string]any{"a": "abcdxxxx", "b": "axy", "c": "abcdefgx"})
	second = newEntry("k", "g", map[string]any{"a": "abcdefgx", "b": "axy", "c": "abcdxxxx"})
	return x, first, second
}

func TestTiedScoresPairInRecordingOrder(t *testing.T) {
	x, first, second := tiedEntries()
	if s, u := score(x, first), score(x, second); s == u {
		t.Fatalf("the floats must differ for this test to mean anything: %v %v", s, u)
	}
	if c := compareScores(score(x, first), x, first, score(x, second), x, second); c != 0 {
		t.Fatalf("equal scores must compare equal, got %d", c)
	}
	for range 200 {
		x, first, second := tiedEntries()
		partner, _ := pairUp([]*entry{x}, []*entry{first, second}, func(x, y *entry) bool { return true })
		if partner[0] != 0 {
			t.Fatalf("the tie must go to the first candidate, got %d", partner[0])
		}
	}
	resp := func(v map[string]any) record.Call {
		return record.Call{Service: "app", Kind: record.Response, Method: "GET", Path: "/p", Status: 200, Response: v}
	}
	side := func() (a, b, c *Side) {
		x, first, second := tiedEntries()
		return &Side{Name: "a", Calls: []record.Call{resp(x.value)}},
			&Side{Name: "b", Calls: []record.Call{resp(map[string]any{"a": "abzz", "b": "aq", "c": "abzz"})}},
			&Side{Name: "c", Calls: []record.Call{resp(first.value), resp(second.value)}}
	}
	sameEveryTime(t, "tie", 200, side)
	equalReports(t, "tie", side)
}
