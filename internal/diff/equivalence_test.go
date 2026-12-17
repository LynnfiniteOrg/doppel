package diff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/state"
)

type thing struct {
	kind    string
	to      string
	subject string
	text    string
	id      string
	noisy   bool
}

func genThings(rng *rand.Rand, n int) []thing {
	kinds := []string{"email", "email", "sms", "webhook", "stripe", "response", "row", "row", "log"}
	var out []thing
	for range n {
		t := thing{
			kind:    kinds[rng.Intn(len(kinds))],
			to:      []string{"ada@example.com", "bob@example.com", "cy@example.com"}[rng.Intn(3)],
			subject: []string{"Welcome", "Receipt", "Weekly"}[rng.Intn(3)],
			text:    []string{"Hello", "You paid $50", "See you"}[rng.Intn(3)],
			id:      []string{"p1", "p2", "p3", "post7a1x", "post8b2y"}[rng.Intn(5)],
			noisy:   rng.Intn(3) == 0,
		}
		out = append(out, t)
	}
	return out
}

func token(rng *rand.Rand) string {
	switch rng.Intn(3) {
	case 0:
		return fmt.Sprintf("tok%d%c%d", rng.Intn(1000), 'a'+rune(rng.Intn(26)), rng.Intn(1000))
	case 1:
		return time.Date(2026, 1, 5, 9, rng.Intn(60), rng.Intn(60), 0, time.UTC).Format(time.RFC3339)
	default:
		return fmt.Sprintf("rec%04x%04x", rng.Intn(1<<16), rng.Intn(1<<16))
	}
}

func fork(rng *rand.Rand, name string, things []thing, edits bool) *Side {
	ts := append([]thing{}, things...)
	if edits {
		var edited []thing
		for _, t := range ts {
			switch rng.Intn(12) {
			case 0:
				continue
			case 1:
				edited = append(edited, t, t)
				continue
			case 2:
				t.subject += "!"
			case 3:
				t.text = "You paid $5000"
			case 4:
				t.to = "dee@example.com"
			case 5:
				t.id = "p9"
			}
			edited = append(edited, t)
		}
		for i := 1; i < len(edited); i++ {
			if rng.Intn(6) == 0 {
				edited[i-1], edited[i] = edited[i], edited[i-1]
			}
		}
		if rng.Intn(4) == 0 {
			edited = append(edited, genThings(rng, 1+rng.Intn(2))...)
		}
		ts = edited
	}
	side := &Side{Name: name}
	posts := state.Table{Name: "posts", Key: []string{"id"}}
	log := state.Table{Name: "log"}
	seenPost := map[string]bool{}
	for _, t := range ts {
		text, id := t.text, t.id
		if t.noisy {
			text += " " + token(rng)
			if rng.Intn(2) == 0 {
				id = token(rng)
			}
		}
		switch t.kind {
		case "email":
			side.Calls = append(side.Calls, record.Call{Service: "mail", Kind: record.Request, Method: "POST", Path: "/emails", Status: 200,
				Request:  map[string]any{"to": []any{t.to}, "subject": t.subject, "text": text},
				Response: map[string]any{"id": id}})
		case "sms":
			side.Calls = append(side.Calls, record.Call{Service: "sms", Kind: record.Request, Method: "POST", Path: "/2010-04-01/Accounts/AC1/Messages.json", Status: 201,
				Request: map[string]any{"To": t.to, "Body": text}})
		case "webhook":
			side.Calls = append(side.Calls, record.Call{Service: "webhooks", Kind: record.Request, Method: "POST", Path: "/", Status: 200,
				Request: map[string]any{"url": "http://hooks.example.com/" + t.subject, "event": "order.created", "body": map[string]any{"order": id, "note": text}}})
		case "stripe":
			side.Calls = append(side.Calls, record.Call{Service: "stripe", Kind: record.Request, Method: "POST", Path: "/v1/refunds", Status: 200,
				Request: map[string]any{"payment_intent": "pi_" + id}, Response: map[string]any{"id": "re_" + id, "amount": json.Number("500")}})
		case "response":
			side.Calls = append(side.Calls, record.Call{Service: "app", Kind: record.Response, Method: "GET", Path: "/posts/" + id, Status: 200,
				Response: map[string]any{"id": id, "title": t.subject, "body": text, "tags": []any{t.to, t.text}}})
		case "row":
			if seenPost[id] {
				continue
			}
			seenPost[id] = true
			posts.Rows = append(posts.Rows, state.Row{"id": id, "title": t.subject, "body": text, "author_id": json.Number(fmt.Sprint(len(t.to)))})
		case "log":
			log.Rows = append(log.Rows, state.Row{"m": t.subject + " " + text})
		}
	}
	base := []state.Table{
		{Name: "posts", Key: []string{"id"}, Rows: []state.Row{{"id": "p1", "title": "Welcome", "body": "Hello", "author_id": json.Number("15")}}},
		{Name: "log"},
	}
	side.Changes = Compute(base, []state.Table{posts, log})
	return side
}

func equalReports(t *testing.T, label string, side func() (a, b, c *Side)) {
	t.Helper()
	a, b, c := side()
	got := Compare(a, b, c)
	gj, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	got.matches = nil
	var wj []byte
	for attempt := range 200 {
		a, b, c = side()
		want := compareNaive(a, b, c)
		if wj, err = json.Marshal(want); err != nil {
			t.Fatal(err)
		}
		want.matches = nil
		if bytes.Equal(gj, wj) && reflect.DeepEqual(got, want) {
			if attempt > 0 {
				t.Logf("%s: the old code gave this report on its run %d", label, attempt+1)
			}
			return
		}
	}
	t.Fatalf("%s: the report changed\nnew: %s\nold: %s", label, gj, wj)
}

func TestMatchingGivesTheOldReport(t *testing.T) {
	cases := 3000
	if testing.Short() {
		cases = 300
	}
	for seed := range cases {
		rng := rand.New(rand.NewSource(int64(seed)))
		things := genThings(rng, rng.Intn(14))
		withControl := seed%3 != 0
		controlEdits := seed%7 == 0
		equalReports(t, fmt.Sprintf("seed %d", seed), func() (a, b, c *Side) {
			rng := rand.New(rand.NewSource(int64(seed) * 7919))
			a = fork(rng, "a", things, seed%5 == 0)
			b = fork(rng, "b", things, true)
			if withControl {
				c = fork(rng, "c", things, controlEdits)
			}
			return a, b, c
		})
	}
}

func TestMatchingGivesTheOldReportWhenAmbiguous(t *testing.T) {
	resp := func(a, b string) record.Call {
		return record.Call{Service: "app", Kind: record.Response, Method: "GET", Path: "/posts/p1", Status: 200, Response: map[string]any{"a": a, "b": b}}
	}
	side := func() (a, b, c *Side) {
		return &Side{Name: "a", Calls: []record.Call{resp("tok1", "tok2"), resp("tok1", "tok2")}},
			&Side{Name: "b", Calls: []record.Call{resp("tok5", "tok2"), resp("tok1", "tok6")}},
			&Side{Name: "c", Calls: []record.Call{resp("tok3", "tok2"), resp("tok1", "tok4")}}
	}
	equalReports(t, "ambiguous", side)
	a, b, c := side()
	r := Compare(a, b, c)
	found := false
	for _, w := range r.Warnings {
		found = found || strings.Contains(w, "matched several equally well")
	}
	if !found {
		t.Fatalf("the pairing must be ambiguous: %v", r.Warnings)
	}
}

func TestMatchingGivesTheOldReportAtSize(t *testing.T) {
	for seed := range 6 {
		rng := rand.New(rand.NewSource(int64(seed)))
		things := genThings(rng, 150)
		equalReports(t, fmt.Sprintf("seed %d", seed), func() (a, b, c *Side) {
			rng := rand.New(rand.NewSource(int64(seed) * 104729))
			a = fork(rng, "a", things, false)
			b = fork(rng, "b", things, seed%2 == 0)
			if seed%3 != 0 {
				c = fork(rng, "c", things, false)
			}
			return a, b, c
		})
	}
}
