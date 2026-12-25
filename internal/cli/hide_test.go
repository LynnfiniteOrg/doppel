package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/fakes"
)

const (
	anaToken = "madeupAna7sQpX3bLm9"
	benToken = "madeupBen4nHc6TyD1f"
	pass     = "madeup&pw\"<1>"
)

func changed(path string, a, b any) []diff.ItemDiff {
	side := func(v any) map[string]any {
		return map[string]any{"service": "http.api", "kind": "request", "method": "POST", "path": "/v1/" + path, "host": "api.example.com",
			"to": []any{"ana@example.com"}, "To": "+15550100", "subject": "Hi", "Body": "Hi", "response": map[string]any{path: v}}
	}
	return []diff.ItemDiff{{Change: "changed", A: side(a), B: side(b), Fields: []diff.Field{{Path: "response." + path, A: a, B: b}}}}
}

func only(change string, item map[string]any) diff.ItemDiff {
	if change == "only_in_a" {
		return diff.ItemDiff{Change: change, A: item}
	}
	return diff.ItemDiff{Change: change, B: item}
}

func sections() map[string]*diff.Report {
	link := func(token string) string { return "Hello,\nopen https://app/reset?token=" + token + "&lang=en\n" }
	lineDiff := "--- a/x\n+++ b/x\n@@ -1,2 +1,2 @@\n Hello,\n-open https://app/reset?token=" + anaToken + "&lang=en\n+open https://app/reset?token=" + benToken + "&lang=en\n"
	key := func(c string) string { return strings.Repeat("madeup"+c+"8", 8) }
	keyDiff := "--- a/x\n+++ b/x\n@@ -9,5 +9,5 @@\n " + key("K") + "\n " + key("L") + "\n-" + key("M") + "\n+" + key("N") + "\n " + key("O") + "\n " + key("P") + "\n"
	out := map[string]*diff.Report{
		"database": {Database: []diff.RowDiff{
			{Table: "sessions", Key: map[string]any{"id": anaToken}, A: &diff.ChangeView{Kind: "insert", Row: map[string]any{"id": anaToken}}},
			{Table: "sessions", Key: map[string]any{"id": benToken}, B: &diff.ChangeView{Kind: "insert", Row: map[string]any{"id": benToken}}},
			{Table: "users", Key: map[string]any{"id": json.Number("1")},
				A:      &diff.ChangeView{Kind: "update", Columns: map[string]diff.FromTo{"password": {From: "madeup0", To: pass}}},
				B:      &diff.ChangeView{Kind: "update", Columns: map[string]diff.FromTo{"password": {From: "madeup0", To: pass + "x"}}},
				Fields: []diff.Field{{Path: "after.password", A: pass, B: pass + "x"}}},
		}},
		"files": {Files: []diff.FileDiff{{Path: "mail.txt", Text: lineDiff,
			A: &diff.FileView{Change: "added", Metadata: map[string]string{"auth-token": anaToken}},
			B: &diff.FileView{Change: "added", Metadata: map[string]string{"auth-token": benToken}}}}},
		"calls":   {Calls: changed("token", anaToken, benToken)},
		"secrets": {Calls: changed("client_secret", anaToken, benToken), Responses: changed("api_key", anaToken, benToken)},
		"private keys": {Database: []diff.RowDiff{{Table: "apps", Key: map[string]any{"id": json.Number("1")},
			A:      &diff.ChangeView{Kind: "insert", Row: map[string]any{"id": json.Number("1"), "private_key": "<omitted: 1704 bytes, sha256 madeup1>"}},
			B:      &diff.ChangeView{Kind: "insert", Row: map[string]any{"id": json.Number("1"), "private_key": "<omitted: 1704 bytes, sha256 madeup2>"}},
			Fields: []diff.Field{{Path: "after.private_key", Text: keyDiff, Omitted: &diff.Omitted{A: diff.OmittedValue{Bytes: 1704, SHA256: "madeup1"}, B: diff.OmittedValue{Bytes: 1704, SHA256: "madeup2"}}}}}},
			Files: []diff.FileDiff{{Path: "server.pem", Text: keyDiff, A: &diff.FileView{Change: "modified"}, B: &diff.FileView{Change: "modified"}}}},
		"responses": {Responses: changed("session_token", anaToken, benToken)},
		"blocked":   {Blocked: changed("authorization", "Bearer "+anaToken, "Bearer "+benToken)},
		"sms": {SMS: []diff.ItemDiff{only("only_in_a", map[string]any{"To": "+15550100", "Body": link(anaToken)}),
			only("only_in_b", map[string]any{"To": "+15550100", "Body": link(benToken)})}},
		"emails": {Emails: []diff.ItemDiff{{Change: "changed",
			A:      map[string]any{"to": []any{"ana@example.com"}, "subject": "Token " + anaToken, "text": link(anaToken)},
			B:      map[string]any{"to": []any{"ana@example.com"}, "subject": "Token " + benToken, "text": link(benToken)},
			Fields: []diff.Field{{Path: "text", A: link(anaToken), B: link(benToken), Text: lineDiff}}}}},
		"notes": {Calls: changed("id", "1", "2"), Noise: []string{"x"}, Notes: []string{"see /reset?token=" + anaToken},
			Warnings: []string{"response to GET /login?token=" + benToken + ": sent as is"}},
	}
	for _, s := range fakes.Sections() {
		item := func(token string) map[string]any {
			m := map[string]any{"cookie": "theme=dark; sid=" + token}
			for _, k := range s.Label {
				m[k] = link(token)
			}
			return m
		}
		out[s.Name] = &diff.Report{Extra: map[string][]diff.ItemDiff{s.Name: {only("only_in_a", item(anaToken)), only("only_in_b", item(benToken))}}}
	}
	for _, r := range out {
		r.A, r.B, r.Control = "base-fork", "branch-fork", "control-fork"
	}
	return out
}

var formats = map[string]struct {
	report func(io.Writer, *diff.Report)
	check  func(io.Writer, *engine.CheckResult)
	run    func(io.Writer, *engine.RunResult)
}{
	"text":     {renderDiff, renderCheck, nil},
	"markdown": {renderMarkdown, renderCheckMarkdown, renderRunMarkdown},
}

var anyLabel = regexp.MustCompile(`\[(?:token|session|password|secret) \d+\]`)

func mustHide(t *testing.T, out string, labels int) {
	t.Helper()
	if strings.Contains(out, "madeup") || strings.ContainsAny(out, "\uE000\uE001") {
		t.Errorf("a login is left:\n%s", out)
	}
	seen := map[string]bool{}
	for _, l := range anyLabel.FindAllString(out, -1) {
		seen[l] = true
	}
	if len(seen) != labels {
		t.Errorf("%d labels, want %d:\n%s", len(seen), labels, out)
	}
}

func TestEverySectionHidesLogins(t *testing.T) {
	for name, r := range sections() {
		want := 2
		switch name {
		case "database":
			want = 5
		case "private keys":
			want = 6
		}
		for format, f := range formats {
			t.Run(name+"/"+format, func(t *testing.T) {
				before, _ := json.Marshal(r)
				var clear, out bytes.Buffer
				f.report(&clear, r)
				hideReport(&out, r, f.report)
				if !strings.Contains(clear.String(), "madeup") {
					t.Fatalf("the plain renderer shows no login, so this proves nothing:\n%s", clear.String())
				}
				mustHide(t, out.String(), want)
				if name == "private keys" && strings.Contains(out.String(), "1704") {
					t.Errorf("the size of a key is left:\n%s", out.String())
				}
				if after, _ := json.Marshal(r); !bytes.Equal(before, after) {
					t.Error("the report itself changed")
				}
				saved, err := diff.ParseExpectations(before)
				if err != nil {
					return
				}
				withRules := *r
				withRules.Expectations = saved.Match(&withRules, nil)
				out.Reset()
				hideReport(&out, &withRules, f.report)
				if strings.Contains(out.String(), "madeup") {
					t.Errorf("with --expect:\n%s", out.String())
				}
			})
		}
	}
}

func TestChangeOfALoginShows(t *testing.T) {
	for name, tc := range map[string]struct {
		a, b any
		want string
	}{
		"changed":  {anaToken, benToken, `response.token: "[token 1]" -> "[token 2]"`},
		"appeared": {nil, benToken, `response.token: null -> "[token 1]"`},
		"vanished": {anaToken, nil, `response.token: "[token 1]" -> null`},
		"emptied":  {anaToken, "", `response.token: "[token 1]" -> ""`},
		"no label": {"[token 1]", anaToken, `response.token: "[token 1]" -> "[token 2]"`},
	} {
		var out bytes.Buffer
		hideReport(&out, &diff.Report{Calls: changed("token", tc.a, tc.b)}, renderDiff)
		if !strings.Contains(out.String(), tc.want) {
			t.Errorf("%s: want %s in\n%s", name, tc.want, out.String())
		}
	}
	r := &diff.Report{Calls: changed("token", anaToken, anaToken)}
	r.Calls[0].B.(map[string]any)["path"] = "/v2/token"
	var out bytes.Buffer
	hideReport(&out, r, renderMarkdown)
	mustHide(t, out.String(), 1)
}

func TestLongValuesStillDiffer(t *testing.T) {
	row := func(last string) map[string]any {
		m := map[string]any{"z": last}
		for i := range 9 {
			m[fmt.Sprintf("n%d", i)] = map[string]any{"password": "q"}
		}
		return m
	}
	r := &diff.Report{Calls: changed("body", row("1"), row("2"))}
	r.Calls[0].Fields[0] = diff.Field{Path: "response", A: row("1"), B: row("2")}
	show := func(hide bool) (a, b string) {
		var out bytes.Buffer
		if hide {
			hideReport(&out, r, renderDiff)
		} else {
			renderDiff(&out, r)
		}
		_, line, _ := strings.Cut(out.String(), "    response: ")
		a, b, _ = strings.Cut(strings.TrimSpace(line), " -> ")
		return a, b
	}
	r.Calls[0].Fields[0].A = map[string]any{"a": row("1")["n0"], "b": row("1")["n0"], "c": "0123456789012345678901234567890123456789012345678901234567890123456789012345678901234567", "z": "1"}
	r.Calls[0].Fields[0].B = map[string]any{"a": row("1")["n0"], "b": row("1")["n0"], "c": "0123456789012345678901234567890123456789012345678901234567890123456789012345678901234567", "z": "2"}
	if a, b := show(false); a == b {
		t.Fatalf("should differ in the clear: %s", a)
	}
	if a, b := show(true); a == b || strings.Contains(a, `"q"`) {
		t.Errorf("look alike when hidden:\n%s\n%s", a, b)
	}
}

func checkWithLogins() *engine.CheckResult {
	log := "app: Cookie: theme=dark; sid=" + anaToken + "\n"
	run := func(ok bool) *engine.RunResult {
		return &engine.RunResult{OK: ok, Output: "login failed for password=" + pass + "\n" + log, CodeDir: "/work/app"}
	}
	users := &diff.Report{A: "a1", B: "b1", Calls: changed("password", pass, "madeup2")}
	scenario := func(name string) engine.ScenarioCheckResult {
		return engine.ScenarioCheckResult{Name: name, Changed: true, Base: run(false), Branch: run(false), Diff: users,
			Coverage: &engine.Coverage{Endpoints: []engine.EndpointCoverage{{Method: "GET", Path: "/reset-password/" + benToken, Statuses: []int{200}, Count: 1}}},
			Error:    &engine.Error{Code: engine.ErrAppExited, Message: "the app exited before it was ready: Authorization: Bearer " + anaToken + "\n" + log}}
	}
	r := &engine.CheckResult{Changed: true, Scenarios: []engine.ScenarioCheckResult{scenario("one"), scenario("two")},
		Warnings: []string{"scenario \"one\" got no answer (GET /login?token=" + benToken + " returned 500)"}}
	r.Summary = checkEffectiveSummary(r)
	return r
}

func TestCheckReportsHideLogins(t *testing.T) {
	for format, f := range formats {
		many := checkWithLogins()
		one := checkWithLogins()
		s := one.Scenarios[0]
		one.Scenarios, one.Base, one.Branch, one.Diff, one.Coverage = one.Scenarios[:1], s.Base, s.Branch, s.Diff, s.Coverage
		one.Summary = nil
		one.Summary = checkEffectiveSummary(one)
		for name, r := range map[string]*engine.CheckResult{"one": one, "many": many} {
			before, _ := json.Marshal(r)
			exit := checkExit(r)
			var clear, out bytes.Buffer
			f.check(&clear, r)
			hideCheck(&out, r, f.check)
			want := 4
			if format == "markdown" {
				want = 3
			}
			mustHide(t, out.String(), want)
			if after, _ := json.Marshal(r); !bytes.Equal(before, after) || checkExit(r) != exit {
				t.Errorf("%s %s: the result itself changed", format, name)
			}
			if strings.Count(clear.String(), "\n") != strings.Count(out.String(), "\n") {
				t.Errorf("%s %s: lines appeared or vanished", format, name)
			}
		}
	}
}

func TestSummaryShowsNoStartOfALogin(t *testing.T) {
	section := fakes.Sections()[0]
	item := map[string]any{}
	for _, k := range section.Label {
		item[k] = "https://app.example.com/reset?token=" + anaToken
	}
	d := &diff.Report{A: "a1", B: "b1", Extra: map[string][]diff.ItemDiff{section.Name: {only("only_in_a", item)}}}
	one := engine.ScenarioCheckResult{Name: "one", Changed: true, Diff: d}
	two := one
	two.Name = "two"
	r := &engine.CheckResult{Changed: true, Diff: d, Scenarios: []engine.ScenarioCheckResult{one, two}}
	r.Summary = checkEffectiveSummary(r)
	if text := r.Summary.Top[0].Text; !strings.Contains(text, "token=madeup") || strings.Contains(text, anaToken) {
		t.Fatalf("the summary should cut the token: %s", text)
	}
	for _, f := range formats {
		var out bytes.Buffer
		hideCheck(&out, r, f.check)
		mustHide(t, out.String(), 1)
	}
}

func TestFileNamedAfterALoginShowsItsText(t *testing.T) {
	r := &diff.Report{Files: []diff.FileDiff{{Path: "app/reset_password", Text: "--- a/x\n+++ b/x\n@@ -1 +1 @@\n-old words\n+new words " + anaToken + "\n",
		A: &diff.FileView{Change: "modified"}, B: &diff.FileView{Change: "modified"}}}, Calls: changed("token", anaToken, benToken)}
	for _, f := range formats {
		var out bytes.Buffer
		hideReport(&out, r, f.report)
		if !strings.Contains(out.String(), "-old words\n+new words [token 1]\n") {
			t.Errorf("%s", out.String())
		}
	}
}

func TestRunReportHidesLogins(t *testing.T) {
	r := &engine.RunResult{Scenario: "default", Warnings: []string{"GET /?token=" + anaToken + ": odd"}, Dir: "/store/sessions/" + benToken}
	for _, render := range []func(io.Writer, *engine.RunResult){renderRunMarkdown, func(w io.Writer, r *engine.RunResult) { renderRunErrorMarkdown(w, r, io.EOF) }} {
		var out bytes.Buffer
		hideRun(&out, r, render)
		mustHide(t, out.String(), 1)
	}
	hideRun(io.Discard, r, func(_ io.Writer, hidden *engine.RunResult) {
		if hidden.Dir != r.Dir {
			t.Error("the path of the logs must stay usable")
		}
	})
}

func TestReportsWithoutLoginsAreUnchanged(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("testdata", "*.json"))
	if len(files) == 0 {
		t.Fatal("no fixtures")
	}
	reports := []*diff.Report{textDiffReport(t)}
	for _, f := range files {
		r, _ := loadReport(t, strings.TrimSuffix(filepath.Base(f), ".json"))
		reports = append(reports, &r)
	}
	for _, r := range reports {
		for _, f := range formats {
			var plain, hidden bytes.Buffer
			f.report(&plain, r)
			hideReport(&hidden, r, f.report)
			if !bytes.Equal(plain.Bytes(), hidden.Bytes()) {
				t.Errorf("differs:\n%s", hidden.String())
			}
		}
	}
	r := checkWithLogins()
	again := *r
	again.Summary = nil
	a, _ := json.Marshal(r.Summary)
	b, _ := json.Marshal(checkEffectiveSummary(&again))
	if !bytes.Equal(a, b) {
		t.Errorf("%s\n%s", a, b)
	}
	if _, err := os.Stat("testdata"); err != nil {
		t.Fatal(err)
	}
}
