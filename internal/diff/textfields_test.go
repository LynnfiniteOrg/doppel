package diff

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/state"
)

func applyUnified(t *testing.T, a, diff string) string {
	t.Helper()
	src := splitLines(a)
	lines := splitLines(diff)
	if len(lines) < 2 || !strings.HasPrefix(lines[0], "--- ") || !strings.HasPrefix(lines[1], "+++ ") {
		t.Fatalf("no header: %q", diff)
	}
	var out strings.Builder
	at := 0
	for i := 2; i < len(lines); {
		h := strings.TrimSuffix(lines[i], "\n")
		var start int
		if _, err := fmt.Sscanf(strings.TrimPrefix(h, "@@ -"), "%d", &start); err != nil || !strings.HasPrefix(h, "@@ -") {
			t.Fatalf("bad hunk header %q", h)
		}
		before, _, _ := strings.Cut(strings.TrimPrefix(h, "@@ -"), " ")
		if strings.HasSuffix(before, ",0") {
			start++
		}
		for ; at < start-1; at++ {
			out.WriteString(src[at])
		}
		i++
		for i < len(lines) && !strings.HasPrefix(lines[i], "@@") {
			l := lines[i]
			i++
			content := l[1:]
			if i < len(lines) && strings.HasPrefix(lines[i], "\\") {
				content = strings.TrimSuffix(content, "\n")
				i++
			}
			if l[0] != '+' {
				if at >= len(src) || src[at] != content {
					t.Fatalf("line %q doesn't match line %d of a", l, at+1)
				}
				at++
			}
			if l[0] != '-' {
				out.WriteString(content)
			}
		}
	}
	for ; at < len(src); at++ {
		out.WriteString(src[at])
	}
	return out.String()
}

func TestFieldTextLimits(t *testing.T) {
	page := func(lines int, tail string) string {
		var b strings.Builder
		for i := range lines {
			fmt.Fprintf(&b, "<p>line %d</p>\n", i)
		}
		return b.String() + tail
	}
	big := strings.Repeat("x", fieldTextLimit) + "\n"
	for _, tc := range []struct {
		name     string
		a, b     any
		wantText bool
	}{
		{"lines", page(5, ""), page(6, ""), true},
		{"only one side has lines", "one line", "one line\nand another\n", true},
		{"no line breaks", "<p>a</p>", "<p>b</p>", false},
		{"binary", "base64:/wA=", "base64:/wB=", false},
		{"NUL byte", "a\x00\nb\n", "a\x00\nc\n", false},
		{"not UTF-8", "a\xff\nb\n", "a\xff\nc\n", false},
		{"not strings", map[string]any{"x": "1\n"}, "1\n", false},
		{"a over 1 MiB", big, "x\n", false},
		{"b over 1 MiB", "x\n", big, false},
		{"both at 1 MiB", strings.Repeat("a\n", fieldTextLimit/2), strings.Repeat("a\n", fieldTextLimit/2-1) + "b\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := withText(Field{Path: "response", A: tc.a, B: tc.b})
			if (f.Text != "") != tc.wantText {
				t.Fatalf("text %q, want text: %v", f.Text, tc.wantText)
			}
			if !tc.wantText && (f.Omitted != nil || canonical(f.A) != canonical(tc.a) || canonical(f.B) != canonical(tc.b)) {
				t.Fatalf("a field without text changed: %+v", f)
			}
			if tc.wantText {
				if got := applyUnified(t, tc.a.(string), f.Text); got != tc.b {
					t.Fatalf("the diff doesn't turn a into b")
				}
			}
		})
	}
}

func TestFieldTextLineEndings(t *testing.T) {
	for _, tc := range []struct {
		name, a, b, want string
	}{
		{"CRLF", "one\r\ntwo\r\nthree\r\n", "one\r\n2\r\nthree\r\n", "--- a/body\n+++ b/body\n@@ -1,3 +1,3 @@\n one\r\n-two\r\n+2\r\n three\r\n"},
		{"CRLF against LF", "one\r\ntwo\r\n", "one\ntwo\n", "--- a/body\n+++ b/body\n@@ -1,2 +1,2 @@\n-one\r\n-two\r\n+one\n+two\n"},
		{"newline at the end of a only", "one\ntwo\n", "one\ntwo", "--- a/body\n+++ b/body\n@@ -1,2 +1,2 @@\n one\n-two\n+two\n\\ No newline at end of file\n"},
		{"newline at the end of b only", "one\ntwo", "one\ntwo\n", "--- a/body\n+++ b/body\n@@ -1,2 +1,2 @@\n one\n-two\n\\ No newline at end of file\n+two\n"},
		{"newline at the end of both", "one\ntwo\n", "one\n2\n", "--- a/body\n+++ b/body\n@@ -1,2 +1,2 @@\n one\n-two\n+2\n"},
		{"no newline at the end of either", "one\ntwo", "one\n2", "--- a/body\n+++ b/body\n@@ -1,2 +1,2 @@\n one\n-two\n\\ No newline at end of file\n+2\n\\ No newline at end of file\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := withText(Field{Path: "body", A: tc.a, B: tc.b})
			if f.Text != tc.want {
				t.Fatalf("text\n%q\nwant\n%q", f.Text, tc.want)
			}
			if got := applyUnified(t, tc.a, f.Text); got != tc.b {
				t.Fatalf("the diff gives %q, not %q", got, tc.b)
			}
		})
	}
}

func textOfSize(n int, end string) string {
	tail := end + "\n"
	body := strings.Repeat("0123456789abcde\n", (n-len(tail))/16)
	pad := n - len(tail) - len(body)
	if pad > 0 {
		body += strings.Repeat("-", pad-1) + "\n"
	}
	return body + tail
}

func TestFieldValuesThreshold(t *testing.T) {
	for _, tc := range []struct {
		size int
		keep bool
	}{{keepValuesLimit - 1, true}, {keepValuesLimit, true}, {keepValuesLimit + 1, false}} {
		t.Run(strconv.Itoa(tc.size), func(t *testing.T) {
			a, b := textOfSize(tc.size, "a"), textOfSize(tc.size, "b")
			if len(a) != tc.size || len(b) != tc.size {
				t.Fatalf("sizes %d and %d", len(a), len(b))
			}
			for _, pair := range [][2]string{{a, b}, {"short\n", b}, {a, "short\n"}} {
				f := withText(Field{Path: "response", A: pair[0], B: pair[1]})
				if f.Text == "" {
					t.Fatal("no text")
				}
				if tc.keep {
					if f.Omitted != nil || f.A != pair[0] || f.B != pair[1] {
						t.Fatalf("values not kept: %+v", f.Omitted)
					}
					continue
				}
				if f.A != nil || f.B != nil || f.Omitted == nil {
					t.Fatalf("values kept: %+v", f)
				}
				if f.Omitted.A != omittedValue(pair[0]) || f.Omitted.B != omittedValue(pair[1]) || f.Omitted.A.Bytes != len(pair[0]) {
					t.Fatalf("omitted %+v", f.Omitted)
				}
			}
		})
	}
}

func TestFieldJSON(t *testing.T) {
	big := withText(Field{Path: "response", A: textOfSize(2000, "<a>"), B: textOfSize(2000, "<b>")})
	for _, tc := range []struct {
		name string
		f    Field
		want string
	}{
		{"plain", Field{Path: "n", A: json.Number("1"), B: nil}, `{"path":"n","a":1,"b":null}`},
		{"with text", withText(Field{Path: "t", A: "x\n", B: "<y>\n"}), `{"path":"t","a":"x\n","b":"<y>\n","text":"--- a/t\n+++ b/t\n@@ -1 +1 @@\n-x\n+<y>\n"}`},
		{"omitted", big, `{"path":"response","text":` + strconv.Quote(big.Text) + `,"omitted":{"a":{"bytes":2000,"sha256":"` + big.Omitted.A.SHA256 + `"},"b":{"bytes":2000,"sha256":"` + big.Omitted.B.SHA256 + `"}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, err := marshal(tc.f)
			if err != nil {
				t.Fatal(err)
			}
			if string(b) != tc.want {
				t.Fatalf("got  %s\nwant %s", b, tc.want)
			}
			var back Field
			if err := json.Unmarshal(b, &back); err != nil {
				t.Fatal(err)
			}
			again, _ := marshal(back)
			if string(again) != tc.want {
				t.Fatalf("round trip gave %s", again)
			}
		})
	}
	for _, bad := range []string{
		`{"path":"x","a":1}`,
		`{"path":"x","text":"t"}`,
		`{"path":"x","a":1,"b":2,"omitted":{"a":{"bytes":1,"sha256":"s"},"b":{"bytes":1,"sha256":"s"}},"text":"t"}`,
		`{"path":"x","omitted":{"a":{"bytes":1,"sha256":"s"},"b":{"bytes":1,"sha256":"s"}}}`,
		`{"a":1,"b":2}`,
		`{"path":"x","a":1,"b":2,"c":3}`,
		`{"path":"x","text":"t","omitted":{"a":{"bytes":1,"sha256":"s","x":1},"b":{"bytes":1,"sha256":"s"}}}`,
	} {
		if err := json.Unmarshal([]byte(bad), new(Field)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func pageResponse(path string, lines ...string) record.Call {
	return call("app", record.Response, "GET", path, nil, "<!DOCTYPE html>\n"+strings.Join(lines, "\n")+"\n")
}

func longPage(at int, extra ...string) []string {
	var lines []string
	for i := range 200 {
		if i == at {
			lines = append(lines, extra...)
		}
		lines = append(lines, fmt.Sprintf("<p>paragraph %d</p>", i))
	}
	return lines
}

func TestChangedPageShowsItsLineDiff(t *testing.T) {
	a := &Side{Name: "a", Calls: []record.Call{pageResponse("/", longPage(50, `<meta property="og:title" content="Site">`)...)}}
	b := &Side{Name: "b", Calls: []record.Call{pageResponse("/", longPage(50)...)}}
	r := Compare(a, b, nil)
	if len(r.Responses) != 1 || len(r.Responses[0].Fields) != 1 {
		t.Fatalf("%+v", r.Responses)
	}
	d := r.Responses[0]
	f := d.Fields[0]
	want := "--- a/response\n+++ b/response\n@@ -49,7 +49,6 @@\n <p>paragraph 47</p>\n <p>paragraph 48</p>\n <p>paragraph 49</p>\n-<meta property=\"og:title\" content=\"Site\">\n <p>paragraph 50</p>\n <p>paragraph 51</p>\n <p>paragraph 52</p>\n"
	if f.Path != "response" || f.Text != want || f.Omitted == nil || f.A != nil || f.B != nil {
		t.Fatalf("field %+v\ntext %q", f, f.Text)
	}
	aBody, bBody := a.Calls[0].Response.(string), b.Calls[0].Response.(string)
	if got := d.A.(map[string]any)["response"]; got != omittedValue(aBody).marker() {
		t.Fatalf("a's response %v", got)
	}
	if got := d.B.(map[string]any)["response"]; got != omittedValue(bBody).marker() {
		t.Fatalf("b's response %v", got)
	}
	if d.A.(map[string]any)["path"] != "/" || d.A.(map[string]any)["method"] != "GET" {
		t.Fatalf("item %v", d.A)
	}
	out, _ := json.Marshal(r)
	if strings.Contains(string(out), "paragraph 100") {
		t.Fatal("the report holds a whole page")
	}
	a = &Side{Name: "a", Calls: []record.Call{pageResponse("/", "<p>one</p>", "<p>two</p>")}}
	b = &Side{Name: "b", Calls: []record.Call{pageResponse("/", "<p>one</p>", "<p>2</p>")}}
	d = Compare(a, b, nil).Responses[0]
	if f := d.Fields[0]; f.Text == "" || f.Omitted != nil || f.A != a.Calls[0].Response || d.A.(map[string]any)["response"] != a.Calls[0].Response {
		t.Fatalf("%+v", d)
	}
}

func TestChangedTextColumnShowsItsLineDiff(t *testing.T) {
	post := func(html string) state.Table {
		return state.Table{Name: "posts", Key: []string{"id"}, Rows: []state.Row{{"id": n("1"), "html": html, "title": "T"}}}
	}
	before := strings.Join(longPage(-1), "\n")
	inA := strings.Join(longPage(10, "<p>new in a</p>"), "\n")
	inB := strings.Join(longPage(10, "<p>new in b</p>"), "\n")
	base := []state.Table{post(before)}
	r := Compare(&Side{Name: "a", Changes: Compute(base, []state.Table{post(inA)})}, &Side{Name: "b", Changes: Compute(base, []state.Table{post(inB)})}, nil)
	if len(r.Database) != 1 {
		t.Fatalf("%+v", r.Database)
	}
	d := r.Database[0]
	if len(d.Fields) != 1 || d.Fields[0].Path != "after.html" || d.Fields[0].Omitted == nil || !strings.Contains(d.Fields[0].Text, "-<p>new in a</p>\n+<p>new in b</p>\n") {
		t.Fatalf("%+v", d.Fields)
	}
	for _, side := range []struct {
		v        *ChangeView
		to, from string
	}{{d.A, inA, before}, {d.B, inB, before}} {
		c := side.v.Columns["html"]
		if c.To != omittedValue(side.to).marker() || c.From != omittedValue(side.from).marker() {
			t.Fatalf("html column %+v", c)
		}
	}
	out, _ := json.Marshal(r)
	if strings.Contains(string(out), "paragraph 100") {
		t.Fatal("the report holds a whole post")
	}
	e, err := ParseExpectations(out)
	if err != nil {
		t.Fatal(err)
	}
	if res := e.Match(r, nil); !res.AsExpected || len(res.Expected) != 1 {
		t.Fatalf("%+v", res)
	}
	other := strings.Join(longPage(10, "<p>other in b</p>"), "\n")
	r2 := Compare(&Side{Name: "a", Changes: Compute(base, []state.Table{post(inA)})}, &Side{Name: "b", Changes: Compute(base, []state.Table{post(other)})}, nil)
	if res := e.Match(r2, nil); res.AsExpected || len(res.Unexpected) != 1 || len(res.Unmet) != 1 {
		t.Fatalf("%+v", res)
	}
}

func TestTextNoiseIsMaskedBeforeTheDiff(t *testing.T) {
	page := func(token string, extra ...string) record.Call {
		return pageResponse("/", longPage(20, append([]string{`<input name="csrf" value="` + token + `">`}, extra...)...)...)
	}
	a := &Side{Name: "a", Calls: []record.Call{page("tok111aaa")}}
	c := &Side{Name: "c", Calls: []record.Call{page("tok222bbb")}}
	b := &Side{Name: "b", Calls: []record.Call{page("tok333ccc", "<p>added</p>")}}
	r := Compare(a, b, c)
	if len(r.Responses) != 1 {
		t.Fatalf("%+v", r.Responses)
	}
	text := r.Responses[0].Fields[0].Text
	if strings.Contains(text, "tok111") || strings.Contains(text, "tok333") || !strings.Contains(text, "+<p>added</p>") {
		t.Fatalf("text %q", text)
	}
}

func TestLargeTextDiffIsCorrectAndBounded(t *testing.T) {
	for name, pair := range textShapes() {
		t.Run(name, func(t *testing.T) {
			f := withText(Field{Path: "body", A: pair[0], B: pair[1]})
			if f.Text == "" || f.Omitted == nil {
				t.Fatal("no text")
			}
			if got := applyUnified(t, pair[0], f.Text); got != pair[1] {
				t.Fatal("the diff doesn't turn a into b")
			}
		})
	}
}

func textReport(t *testing.T, bExtra string) ([]byte, *Report) {
	t.Helper()
	a := &Side{Name: "a", Calls: []record.Call{pageResponse("/", longPage(30, `<meta name="description" content="x">`)...)}}
	b := &Side{Name: "b", Calls: []record.Call{pageResponse("/", longPage(30, bExtra)...)}}
	r := Compare(a, b, nil)
	out, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var back Report
	if err := expectDecode(out, &back); err != nil {
		t.Fatal(err)
	}
	return out, &back
}

func TestTextApprovalRoundTrips(t *testing.T) {
	saved, r := textReport(t, `<meta name="robots" content="noindex">`)
	e, err := ParseExpectations(saved)
	if err != nil {
		t.Fatal(err)
	}
	if res := e.Match(r, nil); !res.AsExpected || len(res.Expected) != 1 {
		t.Fatalf("same change: %+v", res)
	}
	_, same := textReport(t, `<meta name="robots" content="noindex">`)
	if res := e.Match(same, nil); !res.AsExpected {
		t.Fatalf("rerun: %+v", res)
	}
	_, other := textReport(t, `<meta name="robots" content="index">`)
	if res := e.Match(other, nil); res.AsExpected || len(res.Unexpected) != 1 || len(res.Unmet) != 1 {
		t.Fatalf("another change: %+v", res)
	}
}

func TestHandWrittenTextRules(t *testing.T) {
	_, r := textReport(t, `<meta name="robots" content="noindex">`)
	f := r.Responses[0].Fields[0]
	rule := func(field string) string {
		return `{"expect":[{"section":"responses","match":{"change":"changed","a":{"method":"GET","path":"/"},"b":{"method":"GET","path":"/"},"fields":[` + field + `]}}]}`
	}
	text, _ := json.Marshal(f.Text)
	omitted, _ := json.Marshal(f.Omitted)
	for _, tc := range []struct {
		name, field string
		ok          bool
	}{
		{"path and text", `{"path":"response","text":` + string(text) + `}`, true},
		{"as the report shows it", `{"path":"response","text":` + string(text) + `,"omitted":` + string(omitted) + `}`, true},
		{"another text", `{"path":"response","text":"--- a/response\n+++ b/response\n@@ -1 +1 @@\n-x\n+y\n"}`, false},
		{"another path", `{"path":"request","text":` + string(text) + `}`, false},
		{"other sizes", `{"path":"response","text":` + string(text) + `,"omitted":{"a":{"bytes":1,"sha256":"` + f.Omitted.A.SHA256 + `"},"b":` + mustJSON(f.Omitted.B) + `}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := expectations(t, rule(tc.field))
			if res := e.Match(r, nil); res.AsExpected != tc.ok {
				t.Fatalf("%+v", res)
			}
		})
	}
	a := &Side{Name: "a", Calls: []record.Call{pageResponse("/", "<p>1</p>")}}
	b := &Side{Name: "b", Calls: []record.Call{pageResponse("/", "<p>2</p>")}}
	short := Compare(a, b, nil)
	e := expectations(t, rule(`{"path":"response","a":"<!DOCTYPE html>\n<p>1</p>\n","b":"<!DOCTYPE html>\n<p>2</p>\n"}`))
	if res := e.Match(short, nil); !res.AsExpected {
		t.Fatalf("%+v", res)
	}
	for _, bad := range []string{
		`{"path":"response"}`,
		`{"path":"response","a":"x"}`,
		`{"path":"response","text":""}`,
		`{"path":"response","omitted":` + string(omitted) + `}`,
		`{"path":"response","a":"x","b":"y","text":"t","omitted":` + string(omitted) + `}`,
		`{"path":"response","text":"t","omitted":{"a":{"bytes":1,"sha256":"no"},"b":{"bytes":1,"sha256":"no"}}}`,
		`{"path":"response","text":"t","other":1}`,
	} {
		if _, err := ParseExpectations([]byte(rule(bad))); err == nil {
			t.Errorf("accepted field %s", bad)
		}
	}
	if _, err := ParseExpectations([]byte(`{"expect":[{"section":"database","match":{"table":"posts","key":{"id":1},"column":"html","a":{"from":"x","to":"y"},"b":{"from":"x","to":"z"},"fields":[{"path":"after.html","text":"t"}]}}]}`)); err == nil {
		t.Error("accepted a database field with text alone")
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}
