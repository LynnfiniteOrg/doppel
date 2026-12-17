package diff

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/state"
)

func TestSummarizeSetup(t *testing.T) {
	n := func(s string) json.Number { return json.Number(s) }
	before := []state.Table{
		{Name: "users", Key: []string{"id"}, Columns: []string{"id", "name", "legacy"}, Rows: []state.Row{
			{"id": n("1"), "name": "Ada", "legacy": "x"},
			{"id": n("2"), "name": "bob", "legacy": "y"},
		}},
		{Name: "old", Columns: []string{"id"}},
		{Name: "empty", Columns: []string{"id"}},
	}
	after := []state.Table{
		{Name: "users", Key: []string{"id"}, Columns: []string{"id", "name", "email"}, Rows: []state.Row{
			{"id": n("1"), "name": "Ada", "email": ""},
			{"id": n("2"), "name": "Bob", "email": ""},
			{"id": n("3"), "name": "Cy", "email": "cy@example.com"},
		}},
		{Name: "new", Columns: []string{"id"}},
		{Name: "empty", Columns: []string{"id", "flag"}},
	}
	got := SummarizeSetup(before, after)
	want := map[string]SetupSummary{
		"users": {ColumnsAdded: []string{"email"}, ColumnsRemoved: []string{"legacy"}, Inserted: 1, Updated: 1},
		"old":   {TableRemoved: true},
		"new":   {TableAdded: true},
		"empty": {ColumnsAdded: []string{"flag"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if s := SummarizeSetup(before, before); len(s) != 0 {
		t.Fatalf("no setup changes should summarize to nothing: %+v", s)
	}
}
