package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/state"
)

func textDiffReport(t *testing.T) *diff.Report {
	t.Helper()
	page := func(extra ...string) string {
		var lines []string
		for i := range 120 {
			if i == 40 && extra[0] != "" {
				lines = append(lines, extra...)
			}
			lines = append(lines, fmt.Sprintf("<p>paragraph %d</p>", i))
		}
		return "<!DOCTYPE html>\n" + strings.Join(lines, "\n") + "\n"
	}
	calls := func(pageExtra, note string) []record.Call {
		return []record.Call{
			{Service: "app", Kind: record.Response, Method: "GET", Path: "/", Status: 200, Response: page(pageExtra)},
			{Service: "app", Kind: record.Response, Method: "GET", Path: "/robots.txt", Status: 200, Response: "User-agent: *\n" + note + "\n"},
		}
	}
	post := func(html string) []state.Table {
		return []state.Table{{Name: "posts", Key: []string{"id"}, Rows: []state.Row{{"id": json.Number("7"), "html": html}}}}
	}
	base := post(page(""))
	a := &diff.Side{Name: "a", Changes: diff.Compute(base, post(page(`<p class="a">new</p>`))), Calls: calls(`<meta property="og:title" content="Gazette">`, "Allow: /")}
	b := &diff.Side{Name: "b", Changes: diff.Compute(base, post(page(`<p class="b">new</p>`))), Calls: calls("", "Disallow: /")}
	return diff.Compare(a, b, nil)
}

func goldenText(t *testing.T, name string, out []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if os.Getenv("DOPPEL_UPDATE_REPORT_FIXTURES") == "1" {
		if err := os.WriteFile(path, out, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if want := readGolden(t, path); string(out) != string(want) {
		t.Fatalf("report differs from %s:\n%s", path, out)
	}
}

func TestTextDiffReports(t *testing.T) {
	r := textDiffReport(t)
	var text, md bytes.Buffer
	renderDiff(&text, r)
	goldenText(t, "text-diff.txt", text.Bytes())
	renderMarkdown(&md, r)
	golden(t, "text-diff", md.Bytes())
	for _, out := range []string{text.String(), md.String()} {
		if strings.Contains(out, "paragraph 100") {
			t.Fatal("a report holds a whole page")
		}
	}

	saved, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	e, err := diff.ParseExpectations(saved)
	if err != nil {
		t.Fatal(err)
	}
	r.Expectations = e.Match(r, nil)
	if !r.Expectations.AsExpected || len(r.Expectations.Expected) != 3 {
		t.Fatalf("%+v", r.Expectations)
	}
	md.Reset()
	renderMarkdown(&md, r)
	golden(t, "text-diff-expected", md.Bytes())

	other := textDiffReport(t)
	other.Responses[1].Fields[0].Text = strings.Replace(other.Responses[1].Fields[0].Text, "+Disallow: /", "+Disallow: /private", 1)
	other.Expectations = e.Match(other, nil)
	text.Reset()
	renderDiff(&text, other)
	goldenText(t, "text-diff-unexpected.txt", text.Bytes())
}
