package diff

import (
	"fmt"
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
		at := time.Date(2026, 1, 5, 9, 0, i, 0, time.UTC).Format(time.RFC3339)
		ch := Change{Kind: kind, After: map[string]any{key: id, "name": r.name, "value": r.value, "at": at}}
		if kind == "update" {
			ch.Before = map[string]any{key: id, "name": "", "value": nil, "at": ""}
		}
		changes[fmt.Sprint(id)] = ch
		orders[fmt.Sprint(id)] = Change{Kind: "insert", After: map[string]any{"id": id, "user_id": id, "note": "for " + r.name}}
		list = append(list, map[string]any{"id": id, "name": r.name, "value": r.value})
	}
	c := call("app", record.Response, "GET", "/list", nil, list)
	c.Status = 200
	return &Side{Calls: []record.Call{c}, Changes: Changes{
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
	wrongList.Calls[0].Response.([]any)[1].(map[string]any)["name"] = "WRONG"
	if r := Compare(base, wrongList, control); len(r.Responses) == 0 {
		t.Errorf("a wrong name in a list passed: noise %q", r.Noise)
	}
}

func TestRandomColumnsAreStillLearned(t *testing.T) {
	side := func(first, second any) *Side {
		return savedInOrder("id", "insert", swapRow{"a", first}, swapRow{"b", second})
	}
	for name, v := range map[string][6]any{
		"numbers": {0.12, 0.57, 0.91, 0.33, 0.48, 0.75},
		"text":    {"k3", "x9", "p1", "m4", "z8", "c2"},
	} {
		if r := Compare(side(v[0], v[1]), side(v[4], v[5]), side(v[2], v[3])); len(r.Database) != 0 {
			t.Errorf("%s: %+v", name, r.Database)
		}
	}
	swapped := savedInOrder("id", "insert", swapRow{"b", 0.91}, swapRow{"a", 0.33})
	if r := Compare(side(0.12, 0.57), side(0.48, 0.75), swapped); len(r.Database) != 0 {
		t.Errorf("random values in swapped rows: %+v", r.Database)
	}
}
