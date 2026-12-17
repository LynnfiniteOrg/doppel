package diff

import (
	"bytes"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/inputs"
)

func TestReportHalvesMatchReport(t *testing.T) {
	for _, r := range []*Report{
		{A: "a", B: "b", Setup: []SetupDiff{}, Database: []RowDiff{}, Files: []FileDiff{}, Calls: []ItemDiff{}, Emails: []ItemDiff{}, SMS: []ItemDiff{}, Responses: []ItemDiff{}, Blocked: []ItemDiff{}, Noise: []string{}, Warnings: []string{}},
		{Stale: inputs.Stale, StaleInputs: []inputs.Change{{Kind: "config", Name: "fakes", Change: "changed"}}, A: "a", B: "b", Control: "c", Equal: true,
			Emails: []ItemDiff{{Change: "only_in_a", A: map[string]any{"to": []any{"<x@example.test>"}, "subject": "a & b"}}},
			Noise:  []string{"emails: x"}, Expectations: &ExpectationResult{AsExpected: true, Expected: []ExpectedFinding{}, Unexpected: []Finding{}, Unmet: []UnmetExpectation{}}},
	} {
		whole, err := marshal((*reportJSON)(r))
		if err != nil {
			t.Fatal(err)
		}
		head, tail, err := r.halves()
		if err != nil {
			t.Fatal(err)
		}
		joined := append(append(append([]byte{}, head[:len(head)-1]...), ','), tail[1:]...)
		if !bytes.Equal(whole, joined) {
			t.Fatalf("the halves differ from the report:\n%s\n%s", whole, joined)
		}
	}
}

func TestReportHalvesJSONTagsMatchReport(t *testing.T) {
	jsonTags := func(v any) []string {
		rt := reflect.TypeOf(v)
		var out []string
		for i := range rt.NumField() {
			tag := rt.Field(i).Tag.Get("json")
			name, _, _ := strings.Cut(tag, ",")
			if name != "" && name != "-" {
				out = append(out, name)
			}
		}
		return out
	}
	want := jsonTags(Report{})
	got := append(jsonTags(reportHead{}), jsonTags(reportTail{})...)
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(want, got) {
		t.Fatalf("reportHead+reportTail tags %v differ from Report tags %v", got, want)
	}
}
