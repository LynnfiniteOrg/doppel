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

type swapRow struct {
	name  string
	value any
}

func savedInOrder(key, kind string, rows ...swapRow) *Side {
	changes, orders := map[string]Change{}, map[string]Change{}
	var list []any
	for i, r := range rows {
		id := i + 1
		ch := Change{Kind: kind, After: map[string]any{key: id, "name": r.name, "value": r.value}}
		if kind == "update" {
			ch.Before = map[string]any{key: id, "name": "", "value": nil}
		}
		changes[fmt.Sprint(id)] = ch
		orders[fmt.Sprint(id)] = Change{Kind: "insert", After: map[string]any{"id": id, "user_id": id, "note": "for " + r.name}}
		list = append(list, map[string]any{"id": id, "name": r.name, "value": r.value})
	}
	c := timedCall("GET", "/list", "", 5, 6)
	c.Response = list
	return &Side{Calls: []record.Call{timedCall("POST", "/one", "ok", 1, 3), timedCall("POST", "/two", "ok", 2, 4), c}, Changes: Changes{
		"users":  &TableChanges{Key: []string{key}, Changes: changes},
		"orders": &TableChanges{Key: []string{"id"}, Changes: orders},
	}}
}

func TestSwappedControlRowsHideNoWrongValue(t *testing.T) {
	for name, v := range map[string]struct{ a, b, wrong any }{
		"text":        {"ann", "bob", "bobby"},
		"amount":      {500, 700, 70000},
		"boolean":     {true, false, true},
		"reference":   {"user-11", "user-12", "user-11"},
		"null":        {"ann", "bob", nil},
		"equal value": {true, true, false},
	} {
		for _, key := range []struct{ column, kind string }{{"id", "insert"}, {"slot", "update"}} {
			a, b, wrong := swapRow{"a", v.a}, swapRow{"b", v.b}, swapRow{"b", v.wrong}
			base, control := savedInOrder(key.column, key.kind, a, b), savedInOrder(key.column, key.kind, b, a)
			for order, branch := range map[string]*Side{"base": savedInOrder(key.column, key.kind, a, wrong), "control": savedInOrder(key.column, key.kind, wrong, a)} {
				if r := Compare(base, branch, control); len(r.Database) == 0 {
					t.Errorf("%s, %s, saved in %s's order: the wrong value passed; noise %q", name, key.kind, order, r.Noise)
				}
			}
			for order, branch := range map[string]*Side{"base": savedInOrder(key.column, key.kind, a, b), "control": savedInOrder(key.column, key.kind, b, a)} {
				if r := Compare(base, branch, control); len(r.Database) != 0 {
					t.Errorf("%s, %s, unchanged in %s's order: %+v", name, key.kind, order, r.Database)
				}
			}
		}
	}
}

func TestSwappedControlRowsKeepOtherChecks(t *testing.T) {
	a, b := swapRow{"a", 1}, swapRow{"b", 2}
	base, control := savedInOrder("id", "insert", a, b), savedInOrder("id", "insert", b, a)

	wrongParent := savedInOrder("id", "insert", a, b)
	wrongParent.Changes["orders"].Changes["2"].After["user_id"] = 1
	if r := Compare(base, wrongParent, control); len(r.Database) == 0 {
		t.Errorf("an order saved for the wrong user passed: noise %q", r.Noise)
	}

	wrongList := savedInOrder("id", "insert", a, b)
	wrongList.Calls[2].Response.([]any)[1].(map[string]any)["name"] = "WRONG"
	if r := Compare(base, wrongList, control); len(r.Responses) == 0 {
		t.Errorf("a wrong name in a list passed: noise %q", r.Noise)
	}
}

func table(overlapping bool, columns string, rows ...[]any) *Side {
	changes := map[string]Change{}
	for i, r := range rows {
		after := map[string]any{"id": i + 1}
		for j, col := range strings.Fields(columns) {
			after[col] = r[j]
		}
		changes[fmt.Sprint(i+1)] = Change{Kind: "insert", After: after}
	}
	second := 3
	if overlapping {
		second = 1
	}
	return &Side{
		Calls:   []record.Call{timedCall("POST", "/one", "ok", 0, 2), timedCall("POST", "/two", "ok", second, second+3)},
		Changes: Changes{"t": &TableChanges{Key: []string{"id"}, Changes: changes}},
	}
}

func TestControlNeverHidesAColumnItLeftAlone(t *testing.T) {
	at := func(sec int) string { return time.Date(2026, 1, 5, 9, 0, sec, 0, time.UTC).Format(time.RFC3339) }
	for name, tc := range map[string]struct {
		columns               string
		base, branch, control [][]any
	}{
		"owner":  {"account_id prize", [][]any{{10, "A"}, {20, "B"}}, [][]any{{30, "A"}, {20, "B"}}, [][]any{{10, "B"}, {20, "A"}}},
		"amount": {"amount prize discount", [][]any{{10, "A", 5}, {20, "B", 6}}, [][]any{{999, "A", 5}, {20, "B", 6}}, [][]any{{10, "B", 6}, {20, "A", 5}}},
		"time":   {"name at", [][]any{{"a", at(1)}, {"b", at(2)}}, [][]any{{"a", at(9)}, {"b", at(2)}}, [][]any{{"b", at(1)}, {"a", at(2)}}},
		"ids":    {"user_id", [][]any{{11}, {12}}, [][]any{{11}, {11}}, [][]any{{12}, {11}}},
	} {
		if r := Compare(table(true, tc.columns, tc.base...), table(true, tc.columns, tc.branch...), table(true, tc.columns, tc.control...)); len(r.Database) == 0 {
			t.Errorf("%s: the wrong value passed; noise %q", name, r.Noise)
		}
	}
	batch := func(first, second int) [][]any {
		var rows [][]any
		for i := range 400 {
			rows = append(rows, []any{[]int{first, second}[i/200]})
		}
		return rows
	}
	wrong := batch(5, 6)
	wrong[7][0] = 999
	if r := Compare(table(true, "price", batch(5, 6)...), table(true, "price", wrong...), table(true, "price", batch(6, 5)...)); len(r.Database) == 0 {
		t.Errorf("large batches: the wrong price passed; noise %q", r.Noise)
	}
}

func TestBranchThatMatchesTheControlPasses(t *testing.T) {
	side := func(first, second int) *Side {
		s := table(true, "state worker", []any{"done", first}, []any{"done", second})
		for k, before := range map[string]string{"1": "draft", "2": "review"} {
			ch := s.Changes["t"].Changes[k]
			ch.Kind, ch.Before = "update", map[string]any{"id": ch.After["id"], "state": before, "worker": 0}
			s.Changes["t"].Changes[k] = ch
		}
		return s
	}
	if r := Compare(side(1, 2), side(2, 1), side(2, 1)); !r.Equal {
		t.Errorf("%+v", r.Database)
	}
}

func TestRandomColumnsAreStillLearned(t *testing.T) {
	for name, tc := range map[string]struct {
		overlapping           bool
		columns               string
		base, branch, control [][]any
	}{
		"numbers":                       {true, "name v", [][]any{{"a", .12}, {"b", .57}}, [][]any{{"a", .48}, {"b", .75}}, [][]any{{"a", .91}, {"b", .33}}},
		"text in swapped rows":          {true, "name v", [][]any{{"a", "k3"}, {"b", "x9"}}, [][]any{{"a", "z8"}, {"b", "c2"}}, [][]any{{"b", "p1"}, {"a", "m4"}}},
		"numbers that meet by chance":   {true, "v", [][]any{{1}, {2}}, [][]any{{4}, {5}}, [][]any{{3}, {1}}},
		"small draws, nothing overlaps": {false, "draw", [][]any{{1}, {2}}, [][]any{{3}, {4}}, [][]any{{2}, {1}}},
	} {
		if r := Compare(table(tc.overlapping, tc.columns, tc.base...), table(tc.overlapping, tc.columns, tc.branch...), table(tc.overlapping, tc.columns, tc.control...)); len(r.Database) != 0 {
			t.Errorf("%s: %+v", name, r.Database)
		}
	}
}

func TestOverlapsNeverLowerTheBarForRows(t *testing.T) {
	var stricter, passed int
	for seed := range int64(3000) {
		rng := rand.New(rand.NewSource(seed))
		n := 2 + rng.Intn(3)
		draw := func() any { return []any{rng.Intn(3), rng.Intn(1000), []string{"x", "y"}[rng.Intn(2)]}[rng.Intn(3)] }
		var saved [][]any
		for i := range n {
			saved = append(saved, []any{string(rune('a' + i)), i%2 == 0, 10 + i%3})
		}
		random := rng.Intn(3) == 0
		save := func(rows [][]any, order []int, wrong bool) (timed, untimed *Side) {
			var out [][]any
			for _, i := range order {
				last := any("same")
				if random {
					last = draw()
				}
				out = append(out, append(slices.Clone(rows[i]), last))
			}
			if wrong {
				out[rng.Intn(n)][rng.Intn(3)] = draw()
			}
			timed = table(true, "name flag owner_id last", out...)
			untimed = &Side{Calls: slices.Clone(timed.Calls), Changes: timed.Changes}
			for i := range untimed.Calls {
				untimed.Calls[i].Span = nil
			}
			return timed, untimed
		}
		wrong := rng.Intn(2) == 0
		a, plainA := save(saved, rng.Perm(n), false)
		b, plainB := save(saved, rng.Perm(n), wrong)
		c, plainC := save(saved, rng.Perm(n), false)
		now, before := len(Compare(a, b, c).Database), len(Compare(plainA, plainB, plainC).Database)
		switch {
		case before > 0 && now == 0:
			t.Fatalf("seed %d: a difference is hidden once requests overlap", seed)
		case before == 0 && now > 0 && !wrong && !random:
			t.Fatalf("seed %d: the same values saved in another order are reported", seed)
		case before == 0 && now > 0:
			stricter++
		case now == 0:
			passed++
		}
	}
	if stricter == 0 || passed == 0 {
		t.Fatalf("%d stricter, %d passed; the test needs both kinds", stricter, passed)
	}
	t.Logf("%d stricter, %d passed", stricter, passed)
}

func TestTimesSavedDuringOverlapsAreStillLearned(t *testing.T) {
	at := func(sec int) time.Time { return time.Date(2026, 1, 5, 9, 0, sec, 0, time.UTC) }
	side := func(firstName, secondName string, first, second int) *Side {
		s := table(true, "name at", []any{firstName, at(first).Format(time.RFC3339)}, []any{secondName, at(second).Format(time.RFC3339)})
		for i := range s.Calls {
			s.Calls[i].Span.From, s.Calls[i].Span.To = at(1), at(2)
		}
		return s
	}
	for name, tc := range map[string]struct {
		base, branch, control *Side
		equal                 bool
	}{
		"both saved the later time":    {side("a", "b", 1, 2), side("a", "b", 2, 2), side("a", "b", 2, 1), true},
		"names swapped as well":        {side("a", "b", 1, 2), side("a", "b", 2, 2), side("b", "a", 2, 1), true},
		"a wrong name":                 {side("a", "b", 1, 2), side("a", "a", 2, 2), side("b", "a", 2, 1), false},
		"times the app chose, swapped": {side("a", "b", 30, 40), side("a", "b", 40, 40), side("a", "b", 40, 30), false},
	} {
		if r := Compare(tc.base, tc.branch, tc.control); r.Equal != tc.equal {
			t.Errorf("%s: equal %v, noise %q, %+v", name, r.Equal, r.Noise, r.Database)
		}
	}
}
