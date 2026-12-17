package diff

import (
	"encoding/json"
	"math"
	"reflect"
	"regexp"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/state"
)

func TestIdenticalValuePreservesCanonicalJSON(t *testing.T) {
	values := []any{nil, true, 0, "0", json.Number("0"), json.Number("-0"), json.Number("0.0"),
		float64(0), math.Copysign(0, -1), []any(nil), []any{}, map[string]any(nil), map[string]any{},
		map[string]any{"k": nil}, map[string]any{"other": nil}, []any{"a", 1}, []any{1, "a"}}
	for _, a := range values {
		for _, b := range values {
			if identicalValue(a, b) && canonical(a) != canonical(b) {
				t.Fatalf("treated %s and %s as identical", canonical(a), canonical(b))
			}
		}
	}
}

func TestFastRowComparisonPreservesCanonicalJSON(t *testing.T) {
	values := []any{nil, true, false, "", "plain", "<>&\"\\\n", "é ", string([]byte{0xff}), string([]byte{0xfe}),
		json.Number(""), json.Number("0"), json.Number("1"), json.Number("1.0"), json.Number("9007199254740993"),
		json.Number("+Inf"), json.Number("-Inf"), int64(1), float64(1), map[string]any{"nested": []any{nil, "x", json.Number("2")}}}
	rows := []state.Row{nil, {}, {"missing": nil}, {string([]byte{0xff}): "v"}, {string([]byte{0xfe}): "v"}}
	for _, v := range values {
		rows = append(rows, state.Row{"value": v})
	}

	for _, first := range []any{json.Number("+Inf"), json.Number(""), string([]byte{0xff}), "plain"} {
		for _, v := range values {
			rows = append(rows, state.Row{"a": first, "value": v})
		}
	}
	for _, a := range rows {
		for _, b := range rows {
			if got, want := equalRow(a, b), canonical(a) == canonical(b); got != want {
				t.Fatalf("equalRow(%#v, %#v) = %v; canonical says %v", a, b, got, want)
			}
		}
	}
}

func TestFastSingleStringKeyPreservesCanonicalJSON(t *testing.T) {
	for _, s := range []string{"", "key", "<>&", "\"\\\n\x00", "\x7f", "é  ", string([]byte{0xff})} {
		got := rowKey([]string{"id"}, state.Row{"id": s})
		want := canonical([]any{s})
		if got != want {
			t.Fatalf("key %q: got %s want %s", s, got, want)
		}
	}
}

func TestScanTokensMatchesRegexp(t *testing.T) {
	re := regexp.MustCompile(`[A-Za-z0-9_]+|[^A-Za-z0-9_]+`)
	cases := []string{
		"",
		"plain",
		"---",
		"hello_world 123!",
		`<tr><td>Row 1</td><td><a href="/items/a1b2c3">open</a></td></tr>`,
		`{"id":"abc-123","n":42.5,"text":"café naïve 日本語"}`,
		"a\x00b\xff\xfe_c",
	}
	for _, s := range cases {
		got := scanTokens(s)
		want := re.FindAllString(s, -1)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("scanTokens(%q) = %#v, want %#v", s, got, want)
		}
	}
}

func TestTemplateMergeConsecutiveGaps(t *testing.T) {
	a := "tok: aa.bb/cc dd end"
	c := "tok: xx.yy/zz ww end"
	tm := newTemplate(a, c)
	if tm == nil {
		t.Fatal("expected template")
	}
	if !tm.accepts("tok: 11-22 33 end") {
		t.Fatal("merged gap should accept another random token")
	}
	if tm.accepts("tok: 11-22 33 changed") {
		t.Fatal("literal suffix change must not be accepted")
	}
}
