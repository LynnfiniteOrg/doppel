package e2e

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestTextResponseDiffs(t *testing.T) {
	t.Parallel()
	const site = `const SITE = "The Doppel Gazette";`
	app := fixtureApp(t, "textdiff", "", "", "")
	planted := fixtureApp(t, "textdiff", "textdiff/server.mjs", site, `const SITE = "The Doppel Times";`)
	e := &env{t: t, b: backend{"sqlite", "doppel.textdiff.json"}, app: app, store: filepath.Join(t.TempDir(), "store")}

	if same := e.check(0, "--code", app); same.Changed || !same.Diff.Equal {
		t.Fatalf("the same code must give an empty diff: %+v", same.Diff)
	}

	data, code := e.doppel("check", "--code", planted)
	var c checkOut
	if err := json.Unmarshal(data, &c); err != nil || code != 1 || !c.Changed {
		t.Fatalf("planted change: exit %d %s", code, data)
	}
	if strings.Contains(string(data), "Front page line 30,") || strings.Contains(string(data), "Paragraph 30 of") {
		t.Fatalf("the report holds a whole page or article:\n%s", data)
	}
	if len(c.Diff.Responses) != 2 || len(c.Diff.Database) != 1 || len(c.Diff.Calls)+len(c.Diff.Files)+len(c.Diff.Emails) != 0 {
		t.Fatalf("want the page, robots.txt and the article: %s", data)
	}
	field := func(item map[string]any) map[string]any {
		t.Helper()
		fields, _ := item["fields"].([]any)
		if len(fields) != 1 {
			t.Fatalf("want one field: %v", item)
		}
		f, _ := fields[0].(map[string]any)
		return f
	}
	for _, r := range c.Diff.Responses {
		a, _ := r["a"].(map[string]any)
		f := field(r)
		text, _ := f["text"].(string)
		_, hasA := f["a"]
		_, omitted := f["omitted"]
		switch a["path"] {
		case "/":
			want := "--- a/response\n+++ b/response\n@@ -1,8 +1,8 @@\n <!DOCTYPE html>\n <html>\n <head>\n-  <title>The Doppel Gazette</title>\n-  <meta property=\"og:site_name\" content=\"The Doppel Gazette\">\n+  <title>The Doppel Times</title>\n+  <meta property=\"og:site_name\" content=\"The Doppel Times\">\n </head>\n <body>\n   <a href=\"/articles/1\">Rivers in spring</a>\n"
			if !strings.HasPrefix(text, want) || !strings.Contains(text, "-  <footer>The Doppel Gazette</footer>\n+  <footer>The Doppel Times</footer>\n") {
				t.Fatalf("the page's diff:\n%s", text)
			}
			body, _ := a["response"].(string)
			if hasA || !omitted || !strings.HasPrefix(body, "<omitted: ") {
				t.Fatalf("the page's values must be left out: %v", r)
			}
		case "/robots.txt":
			if text != "--- a/response\n+++ b/response\n@@ -1,3 +1,3 @@\n-# The Doppel Gazette\n+# The Doppel Times\n User-agent: *\n Allow: /\n" || !hasA || omitted {
				t.Fatalf("robots.txt keeps its values beside its diff: %v", f)
			}
		default:
			t.Fatalf("unexpected response %v", r)
		}
	}
	row := c.Diff.Database[0]
	if f := field(row); f["path"] != "after.html" || f["omitted"] == nil || !strings.Contains(f["text"].(string), "-  <footer>Published by The Doppel Gazette</footer>\n+  <footer>Published by The Doppel Times</footer>\n") {
		t.Fatalf("the article's column: %v", row)
	}

	for _, format := range []string{"text", "markdown"} {
		out, code := e.checkText("--code", planted, "--format", format)
		if code != 1 || !strings.Contains(out, "-  <title>The Doppel Gazette</title>\n-  <meta") || !strings.Contains(out, "+  <title>The Doppel Times</title>\n") || strings.Contains(out, "Front page line 30,") {
			t.Fatalf("%s report: exit %d\n%s", format, code, out)
		}
	}

	saved := expectFile(t, data)
	approved := e.check(0, "--code", planted, "--expect", saved)
	if !approved.Expectations.AsExpected || len(approved.Expectations.Expected) != 3 {
		t.Fatalf("rerun with the approval: %+v", approved.Expectations)
	}
	other := fixtureApp(t, "textdiff", "textdiff/server.mjs", site, `const SITE = "The Doppel Post";`)
	rejected := e.check(1, "--code", other, "--expect", saved)
	if r := rejected.Expectations; r.AsExpected || len(r.Unexpected) != 3 || len(r.Unmet) != 3 {
		t.Fatalf("another change must not be approved: %+v", r)
	}
}
