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

func TestIdenticalCallsAndRowsMatchFullComparison(t *testing.T) {
	makeSide := func(name, subject, recipient, response, value string) *Side {
		mail := record.Call{Service: "mailgun", Kind: record.Request, Method: "POST",
			Path: "/v3/example.test/messages", Status: 200, Request: map[string]any{
				"from": "news@example.test", "to": []any{"first@example.test", recipient},
				"subject": subject, "text": "Hello %recipient.name%",
				"recipient-variables": `{"first@example.test":{"name":"Ada"},"last@example.test":{"name":"Tom"}}`,
			}}
		data := record.Call{Service: "app", Kind: record.Response, Method: "GET", Path: "/issue", Status: 200,
			Headers: map[string]any{"content-type": "application/json"}, Query: map[string]any{"tag": []any{"weekly"}},
			Response: map[string]any{"item": []any{map[string]any{"message": response}}}}
		return &Side{Name: name, Calls: []record.Call{data, mail}, Changes: Compute(nil, []state.Table{
			{Name: "issues", Key: []string{"number"}, Rows: []state.Row{{"number": json.Number("42"), "title": value}}},
		})}
	}
	for _, change := range []string{"none", "subject", "recipient", "response", "header", "query", "row", "noisy control"} {
		for _, withControl := range []bool{false, true} {
			equalReports(t, fmt.Sprintf("%s, control=%v", change, withControl), func() (a, b, c *Side) {
				original := func(name string) *Side {
					return makeSide(name, "Issue", "last@example.test", "message", "title")
				}
				a, b = original("a"), original("b")
				if withControl {
					c = original("c")
				}
				switch change {
				case "subject":
					b.Calls[1].Request.(map[string]any)["subject"] = "Correction"
				case "recipient":
					b.Calls[1].Request.(map[string]any)["to"].([]any)[1] = "another@example.test"
				case "response":
					b.Calls[0].Response = map[string]any{"item": []any{map[string]any{"message": "edit"}}}
				case "header":
					b.Calls[0].Headers["content-type"] = "text/plain"
				case "query":
					b.Calls[0].Query = nil
				case "row":
					b = makeSide("b", "Issue", "last@example.test", "message", "new title")
				case "noisy control":
					if c != nil {
						c = makeSide("c", "Issue", "last@example.test", "new message", "title")
					}
				}
				return
			})
		}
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

func TestReorderedMatchesExhaustiveSearch(t *testing.T) {
	element := func(v any) *entry {
		e := &entry{leaves: map[string]any{}}
		flatten(v, "", e.leaves)
		return e
	}
	exhaustive := func(a, c []any) bool {
		for i, v := range a {
			x := element(v)
			same := scoreNaive(x, element(c[i]))
			for j, w := range c {
				if i != j && scoreNaive(x, element(w)) > same+1e-9 {
					return true
				}
			}
		}
		return false
	}
	rng := rand.New(rand.NewSource(42))
	values := []any{nil, false, true, 1, n("1"), n("1.0"), "1", "tok-a", "tok-b",
		[]any{}, map[string]any{}, []any{1, 2}, []any{2, 1}, map[string]any{"path": "/a/b"}}
	pick := func() any { return values[rng.Intn(len(values))] }
	for trial := range 500 {
		a, c := make([]any, 8), make([]any, 8)
		for i := range a {
			id, v := rng.Intn(4), pick()
			a[i] = map[string]any{"id": n(fmt.Sprint(id)), "v": v, "stamp": "2026-01-01"}
			c[i] = map[string]any{"id": id, "v": v, "stamp": "2026-01-02"}
			switch rng.Intn(6) {
			case 0:
				a[i], c[i] = pick(), pick()
			case 1:
				c[i] = map[string]any{"id": id, "v": pick()}
			case 2:
				c[i] = a[i]
			}
		}
		if trial%2 == 0 {
			c[5], c[7] = c[7], c[5]
		}
		if got, want := reordered(a, c), exhaustive(a, c); got != want {
			t.Fatalf("case %d: reordered(%#v, %#v) = %v, want %v", trial, a, c, got, want)
		}
	}
}

func TestReorderedAfterFirstSearch(t *testing.T) {
	row := func(id any, label string) any {
		return map[string]any{"id": id, "label": label}
	}
	a := []any{row(30, "a"), row(n("1"), "b"), row(1, "b")}
	c := []any{row(30, "x"), row(1, "x"), row(1, "b")}
	if !reordered(a, c) {
		t.Fatal("the last row is a better match among equal numeric IDs")
	}
	c[2] = row(2, "b")
	if reordered(a, c) {
		t.Fatal("a tie must not count as reordering")
	}
	a = []any{"X", "prefix-one", "prefix-two"}
	c = []any{"Y", "other", "prefix-two"}
	if !reordered(a, c) {
		t.Fatal("a partial string match can beat the same-position score")
	}
}

func TestMatchingWithIdenticalPrefixAndControl(t *testing.T) {
	side := func(name string, values ...any) *Side {
		s := &Side{Name: name}
		for _, v := range values {
			s.Calls = append(s.Calls, call("app", record.Response, "GET", "/items", nil, v))
		}
		return s
	}
	for _, controlled := range []bool{false, true} {
		equalReports(t, fmt.Sprintf("controlled=%v", controlled), func() (a, b, c *Side) {
			a = side("a", "same", "same", "other", "same", "end", "removed")
			b = side("b", "same", "same", "same", "other", "end", "added", "extra")
			if controlled {
				c = side("c", "same", "same", "other", "same", "end", "removed")
			}
			return a, b, c
		})
	}
}

func TestControlRepeatedOrders(t *testing.T) {
	equalReports(t, "reordered controls", func() (a, b, c *Side) {
		a = repeatedOrders("a", "2026-01-05T09:00:01Z", 24, false)
		b = repeatedOrders("b", "2026-01-05T09:00:02Z", 24, true)
		c = repeatedOrders("c", "2026-01-05T09:00:03Z", 24, false)
		c.Calls[0], c.Calls[23] = c.Calls[23], c.Calls[0]
		return a, b, c
	})
}

func TestControlUniqueIDWithBetterAlternative(t *testing.T) {
	equalReports(t, "unique ID but other fields disagree", func() (a, b, c *Side) {
		a = repeatedOrders("a", "2026-01-05T09:00:01Z", 24, false)
		b = repeatedOrders("b", "2026-01-05T09:00:02Z", 24, true)
		c = repeatedOrders("c", "2026-01-05T09:00:03Z", 24, false)
		c.Calls[0].Response = map[string]any{"amount": n("900"), "status": "cancelled"}
		return a, b, c
	})
}

func TestControlPartnersCompeteForSameMatch(t *testing.T) {
	order := func(id, amount int) *entry {
		return newEntry("/orders", "orders", map[string]any{
			"method": "POST", "status": 200, "id": id, "amount": amount,
		})
	}
	xs := []*entry{order(1, 500), order(1, 550)}
	ys := []*entry{order(1, 550), order(2, 600)}
	partners, ambiguous := pairUp(xs, ys, func(x, y *entry) bool { return true })
	if partners[0] != 1 || partners[1] != 0 || ambiguous[0] || ambiguous[1] {
		t.Fatalf("partners = %v, ambiguous = %v", partners, ambiguous)
	}
}
