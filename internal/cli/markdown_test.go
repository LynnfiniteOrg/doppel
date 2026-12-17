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
	"github.com/LynnfiniteOrg/doppel/internal/engine"
)

func TestMarkdownGolden(t *testing.T) {
	for _, name := range []string{"empty", "refund", "expected-refund", "unexpected-refund"} {
		t.Run(name, func(t *testing.T) {
			fixture := name
			if strings.HasSuffix(name, "-refund") {
				fixture = "refund"
			}
			report, data := loadReport(t, fixture)
			if fixture != name {
				expectData := data
				if name == "unexpected-refund" {
					expectData = []byte(`{"expect":[
{"id":"refund","section":"calls","match":{"change":"only_in_a","a":{"service":"stripe","kind":"request","method":"POST","path":"/v1/refunds","request":{"payment_intent":"pi_doppel00000000000001"}},"b":null}},
{"id":"never-sent","section":"emails","match":{"change":"only_in_b","a":null,"b":{"to":["ops@example.test"],"subject":"Deployed"}}}
]}`)
				}
				expect, err := diff.ParseExpectations(expectData)
				if err != nil {
					t.Fatal(err)
				}
				report.Expectations = expect.Match(&report, nil)
			}
			var out bytes.Buffer
			renderMarkdown(&out, &report)
			golden(t, name, out.Bytes())
		})
	}
}

func loadReport(t *testing.T, name string) (diff.Report, []byte) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var report diff.Report
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&report); err != nil {
		t.Fatal(err)
	}
	return report, data
}

func mainError(t *testing.T, args ...string) engine.Error {
	t.Helper()
	var out, stderr bytes.Buffer
	code := Main(args, &out, &stderr)
	var got struct {
		Error engine.Error `json:"error"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || code != ExitError {
		t.Fatalf("%v: exit %d: %s: %v", args, code, out.String(), err)
	}
	return got.Error
}

func golden(t *testing.T, name string, out []byte) {
	t.Helper()
	path := filepath.Join("testdata", name+".md")
	if os.Getenv("DOPPEL_UPDATE_REPORT_FIXTURES") == "1" {
		if err := os.WriteFile(path, out, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want := readGolden(t, path)
	if string(out) != string(want) {
		t.Fatalf("Markdown differs from %s:\n%s", path, out)
	}
}

func readGolden(t *testing.T, path string) []byte {
	t.Helper()
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := crlfError(path, want); err != nil {
		t.Fatal(err)
	}
	return want
}

func crlfError(path string, data []byte) error {
	if !bytes.Contains(data, []byte("\r\n")) {
		return nil
	}
	return fmt.Errorf("%s has CRLF line endings, so it can't match the report, which has LF. The checkout "+
		"predates the repository's .gitattributes or was made with core.autocrlf=true. With a clean tree, "+
		"rewrite the CRLF files: git ls-files --eol | grep 'w/crlf' | awk '{print $NF}' | xargs rm -f && "+
		"git checkout -- .", path)
}

func TestCRLFGoldenIsCaught(t *testing.T) {
	if err := crlfError("x.md", []byte("a\nb\n")); err != nil {
		t.Fatal(err)
	}
	err := crlfError("x.md", []byte("a\r\nb\r\n"))
	if err == nil || !strings.Contains(err.Error(), "core.autocrlf") || !strings.Contains(err.Error(), "git checkout -- .") {
		t.Fatalf("%v", err)
	}
}

func TestCheckMarkdownGoldenWithExpectations(t *testing.T) {
	report, _ := loadReport(t, "refund")
	report.A, report.B = "check-0badf00d-base", "check-0badf00d-branch"
	report.Warnings = []string{"fork check-0badf00d-branch: the app died during 1 of its runs, so they may be incomplete"}
	expect, err := diff.ParseExpectations([]byte(`{"expect":[
{"id":"refund","section":"calls","match":{"change":"only_in_a","a":{"service":"stripe","kind":"request","method":"POST","path":"/v1/refunds","request":{"payment_intent":"pi_doppel00000000000001"}},"b":null}},
{"id":"fails-now","section":"scenario","match":{"a":{"ok":true,"exit_code":0},"b":{"ok":false,"exit_code":3}}},
{"id":"never-sent","section":"emails","match":{"change":"only_in_b","a":null,"b":{"to":["ops@example.test"],"subject":"Deployed"}}}
]}`))
	if err != nil {
		t.Fatal(err)
	}
	report.Expectations = expect.Match(&report, diff.ScenarioDifference(true, 0, false, 3))
	r := &engine.CheckResult{Changed: true, Base: &engine.RunResult{OK: true}, Branch: &engine.RunResult{ExitCode: 3},
		Diff: &report, Expectations: report.Expectations, Forks: []string{report.A, report.B}}
	var out bytes.Buffer
	renderCheckMarkdown(&out, r)
	if strings.Contains(out.String(), "0badf00d") {
		t.Fatalf("generated fork names leaked into the report:\n%s", out.String())
	}
	golden(t, "check-expected-refund", out.Bytes())
}

func TestMarkdownEscapesPayloads(t *testing.T) {
	r := &diff.Report{Database: []diff.RowDiff{{Table: "<img src=x onerror=alert(1)>\n*table*", B: &diff.ChangeView{Kind: "insert", Row: map[string]any{"payload": "```\n</details>\n# injected"}}}}}
	var out bytes.Buffer
	renderMarkdown(&out, r)
	s := out.String()
	if strings.Contains(s, "<img") || !strings.Contains(s, "````json") || strings.Count(s, "</details>") != 1 || strings.Contains(s, "alert(1)&gt;\n") {
		t.Fatal(s)
	}
}

func TestMarkdownCheckExitVerdict(t *testing.T) {
	r := &engine.CheckResult{Changed: true, Base: &engine.RunResult{ExitCode: 0}, Branch: &engine.RunResult{ExitCode: 3}, Diff: &diff.Report{Equal: true}}
	var out bytes.Buffer
	renderCheckMarkdown(&out, r)
	if !strings.HasPrefix(out.String(), "**Behavior changed.**") || !strings.Contains(out.String(), "base **0**, branch **3**") {
		t.Fatal(out.String())
	}
}

func TestInvalidReportFormats(t *testing.T) {
	for _, args := range [][]string{
		{"diff", "a", "b", "--format", "html", "--json"},
		{"diff", "a", "b", "--format", "markdown", "--json"},
		{"check", "--code", "missing", "--format", "markdown", "--json"},
	} {
		if e := mainError(t, args...); e.Code != "usage" {
			t.Fatalf("%v: %+v", args, e)
		}
	}
}

func TestMarkdownCheckWarningsAreStable(t *testing.T) {
	var previous string
	for _, token := range []string{"12345678", "deadbeef"} {
		a, b := "check-"+token+"-base", "check-"+token+"-branch"
		warning := "fork " + b + ": the app died during 1 of its runs, so they may be incomplete"
		report := &diff.Report{A: a, B: b, Equal: true, Warnings: []string{warning}}
		r := &engine.CheckResult{Base: &engine.RunResult{}, Branch: &engine.RunResult{}, Diff: report}
		var out bytes.Buffer
		renderCheckMarkdown(&out, r)
		if strings.Contains(out.String(), token) || !strings.Contains(out.String(), "branch: the app died") || (previous != "" && out.String() != previous) {
			t.Fatal(out.String())
		}
		if report.Warnings[0] != warning {
			t.Fatal("renderer modified JSON report")
		}
		previous = out.String()
	}
}

func TestMarkdownCheckControl(t *testing.T) {
	var previous string
	for _, token := range []string{"12345678", "deadbeef"} {
		a, b, c := "check-"+token+"-base", "check-"+token+"-branch", "check-"+token+"-control"
		warnings := []string{
			"fork " + c + ": the app died during 1 of its runs, so they may be incomplete",
			"table users: 1 of " + a + "'s had no counterpart in the control fork, so nothing is ignored for them",
		}
		report := &diff.Report{A: a, B: b, Control: c, Equal: true, Noise: []string{"database.users.id"}, Warnings: warnings}
		r := &engine.CheckResult{Base: &engine.RunResult{}, Branch: &engine.RunResult{}, Control: &engine.RunResult{ExitCode: 0},
			ControlMode: engine.ControlAuto, ControlChangedOutcome: true, Diff: report}
		var out bytes.Buffer
		renderCheckMarkdown(&out, r)
		s := out.String()
		for _, want := range []string{"**Same behavior.**", "base **0**, branch **0**, control **0**", "1 field differed between its two runs and is ignored as noise",
			"Without the control, this check would have reported a behavior change.", "## Ignored noise", "control: the app died", "1 of base's had no counterpart"} {
			if !strings.Contains(s, want) {
				t.Fatalf("want %q in:\n%s", want, s)
			}
		}
		if strings.Contains(s, token) || (previous != "" && s != previous) {
			t.Fatalf("report names a generated fork or changed:\n%s", s)
		}
		previous = s
	}
}

func TestMarkdownCheckControlNotNeeded(t *testing.T) {
	r := &engine.CheckResult{Base: &engine.RunResult{}, Branch: &engine.RunResult{}, ControlMode: engine.ControlAuto, Diff: &diff.Report{Equal: true}}
	var out bytes.Buffer
	renderCheckMarkdown(&out, r)
	if !strings.Contains(out.String(), "Control (auto): not needed") || strings.Contains(out.String(), "control **") {
		t.Fatal(out.String())
	}
	r.ControlMode = engine.ControlOff
	out.Reset()
	renderCheckMarkdown(&out, r)
	if strings.Contains(strings.ToLower(out.String()), "control") {
		t.Fatalf("no control asked for, none mentioned:\n%s", out.String())
	}
}

func TestMarkdownCheckControlWithUnmatchedItems(t *testing.T) {
	r := &engine.CheckResult{Base: &engine.RunResult{}, Branch: &engine.RunResult{}, Control: &engine.RunResult{},
		Diff: &diff.Report{Equal: true, Warnings: []string{"table users: 1 entry had no counterpart in the control fork"}}}
	var out bytes.Buffer
	renderCheckMarkdown(&out, r)
	if !strings.Contains(out.String(), "No ignorable noise was learned") ||
		!strings.Contains(out.String(), "had no counterpart") || strings.Contains(out.String(), "Nothing differed") {
		t.Fatal(out.String())
	}
	if s := controlSummary(r); !strings.Contains(s, "learned no ignorable noise") {
		t.Fatal(s)
	}
}

func TestCheckControlFlag(t *testing.T) {
	for _, tc := range []struct {
		in, want []string
	}{
		{[]string{"--code", "x", "--control"}, []string{"--code", "x", "--control=always"}},
		{[]string{"--control", "--code", "x"}, []string{"--control=always", "--code", "x"}},
		{[]string{"--control", "auto", "--code", "x"}, []string{"--control=auto", "--code", "x"}},
		{[]string{"-control", "off"}, []string{"-control=off"}},
		{[]string{"--control=auto"}, []string{"--control=auto"}},
		{[]string{"--control", "false", "--json"}, []string{"--control=false", "--json"}},
		{[]string{"--control", "x"}, []string{"--control=x"}},
		{[]string{"--control", "--json"}, []string{"--control=always", "--json"}},
	} {
		if got := optionalValue(tc.in, "control", "always"); strings.Join(got, " ") != strings.Join(tc.want, " ") {
			t.Fatalf("%v: got %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestFileReports(t *testing.T) {
	r := &diff.Report{A: "a", B: "b", Files: []diff.FileDiff{{Path: "receipts/<unsafe>.txt", B: &diff.FileView{Change: "added", Size: 12, SHA256: strings.Repeat("a", 64)}, Text: "--- /dev/null\n+++ b/receipts/<unsafe>.txt\n@@ -0,0 +1 @@\n+```\n"}}}
	var md, plain bytes.Buffer
	renderMarkdown(&md, r)
	renderDiff(&plain, r)
	if !strings.Contains(md.String(), "## Files") || !strings.Contains(md.String(), "````diff") || strings.Contains(md.String(), "### receipts/<unsafe>") || !strings.Contains(md.String(), strings.Repeat("a", 64)) {
		t.Fatal(md.String())
	}
	if !strings.Contains(plain.String(), "differ in 1 place") || !strings.Contains(plain.String(), "+```") || !strings.Contains(plain.String(), "12 bytes") {
		t.Fatal(plain.String())
	}
}

func TestFileFindingLabels(t *testing.T) {
	sum := strings.Repeat("b", 64)
	r := &diff.Report{A: "base", B: "branch", Files: []diff.FileDiff{{Path: "receipts/b1.txt",
		A: &diff.FileView{Change: "added", Size: 10, SHA256: strings.Repeat("a", 64)}, B: &diff.FileView{Change: "added", Size: 11, SHA256: sum},
		Text: "--- a/receipts/b1.txt\n+++ b/receipts/b1.txt\n@@ -1 +1 @@\n-Amount: 1\n+Amount: 10\n"}}}
	e, err := diff.ParseExpectations([]byte(`{"expect":[{"id":"gone","section":"files","match":{"path":"terms.txt","a":null,"b":{"change":"removed","size":6,"sha256":"` + sum + `"}}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Expectations = e.Match(r, nil)
	var md, plain bytes.Buffer
	renderMarkdown(&md, r)
	renderDiff(&plain, r)
	label := "files: receipts/b1.txt (base added, branch added)"
	for _, want := range []string{label, "base: added, 10 bytes", "branch: added, 11 bytes, sha256 " + sum, "+Amount: 10", "gone: files: terms.txt (base unchanged, branch removed)"} {
		if !strings.Contains(plain.String(), want) {
			t.Errorf("text report lacks %q:\n%s", want, plain.String())
		}
	}
	if !strings.Contains(md.String(), label) || !strings.Contains(md.String(), "terms.txt (base unchanged, branch removed) (no matching difference)") {
		t.Errorf("Markdown report:\n%s", md.String())
	}
}

func TestTextReportEscapesControlCharacters(t *testing.T) {
	r := &diff.Report{A: "a", B: "b", Files: []diff.FileDiff{{Path: "x\x1b[2J\x9by.txt\n    a: no change", B: &diff.FileView{Change: "added", Size: 9, SHA256: strings.Repeat("a", 64), Symlink: "t\x07\n"},
		Text: "--- /dev/null\n+++ b/x\n@@ -0,0 +1 @@\n+\x1b[31mred\r\u009b\ttab é\n"}}}
	var plain bytes.Buffer
	renderDiff(&plain, r)
	out := plain.String()
	if strings.ContainsAny(out, "\x1b\x07\r\u009b\ufffd") || !strings.Contains(out, `x\x1b[2J\x9by.txt\x0a    a: no change`+"\n") || !strings.Contains(out, `+\x1b[31mred\x0d\u009b`+"\ttab é\n") || !strings.Contains(out, `-> t\x07\x0a`+"\n") {
		t.Fatalf("%q", out)
	}
	if strings.Count(out, "\n    a: no change") != 1 {
		t.Fatalf("a name forged a line: %q", out)
	}
}

func TestObjectFileText(t *testing.T) {
	got := fileText(&diff.FileView{Change: "added", Size: 3, SHA256: "abc", ContentType: "application/json", Metadata: map[string]string{"z": "1", "booking-id": "b\n1"}})
	if want := `added, 3 bytes, sha256 abc, application/json, metadata booking-id=b\x0a1, metadata z=1`; got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	side := fileSideText(map[string]any{"change": "added", "sha256": "abc", "content_type": "text/plain", "metadata": map[string]any{"k": "v"}})
	if want := "added, 0 bytes, sha256 abc, text/plain, metadata k=v"; side != want {
		t.Fatalf("got %q\nwant %q", side, want)
	}
	mpSide := fileSideText(map[string]any{"change": "added", "sha256": "abc", "content_type": "text/plain", "etag": "dead-2", "checksum": "SHA256/COMPOSITE"})
	if want := "added, 0 bytes, sha256 abc, text/plain, etag dead-2, checksum SHA256/COMPOSITE"; mpSide != want {
		t.Fatalf("got %q\nwant %q", mpSide, want)
	}
}
