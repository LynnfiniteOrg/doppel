package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
)

func TestCheckExit(t *testing.T) {
	for _, tc := range []struct {
		r    engine.CheckResult
		want int
	}{
		{engine.CheckResult{}, ExitOK},
		{engine.CheckResult{Changed: true}, ExitNegative},
		{engine.CheckResult{Changed: true, Expectations: &diff.ExpectationResult{AsExpected: true}}, ExitOK},
		{engine.CheckResult{Expectations: &diff.ExpectationResult{}}, ExitNegative},
	} {
		if got := checkExit(&tc.r); got != tc.want {
			t.Fatalf("%+v: exit %d, want %d", tc.r, got, tc.want)
		}
	}
}

func TestCheckFlagsUsage(t *testing.T) {
	for _, args := range [][]string{
		{"check", "--code", "unused", "--parallel", "0", "--json"},
		{"check", "--code", "unused", "--parallel", "-1", "--json"},
		{"check", "--code", "unused", "--parallel", "bad", "--json"},
	} {
		var out, stderr bytes.Buffer
		code := Main(args, &out, &stderr)
		var got struct{ Error engine.Error }
		if json.Unmarshal(out.Bytes(), &got) != nil || code != ExitError || got.Error.Code != "usage" {
			t.Fatalf("%v: exit %d: %s", args, code, out.String())
		}
	}
}

func multiCheck() *engine.CheckResult {
	return &engine.CheckResult{Changed: true, ControlMode: engine.ControlOff, Warnings: []string{`scenario "new_*" is only in the branch's config, so it wasn't checked: base has nothing to compare it with`}, Scenarios: []engine.ScenarioCheckResult{
		{Name: "cancel", Changed: true, Base: &engine.RunResult{OK: true}, Branch: &engine.RunResult{OK: true}, Diff: &diff.Report{A: "check-random-cancel-base", B: "check-random-cancel-branch",
			Warnings: []string{"fork check-random-cancel-branch: the app died during 1 of its runs, so they may be incomplete"}}},
		{Name: "book", Base: &engine.RunResult{OK: true}, Branch: &engine.RunResult{OK: true}, Diff: &diff.Report{Equal: true}},
		{Name: "failed | *odd*", Base: &engine.RunResult{OK: true}, Error: &engine.Error{Code: "scenario_timeout", Message: "failure in /tmp/generated-path with check-random-base"},
			Kept: true, Forks: []string{"check-random-3-base", "check-random-3-branch"}},
	}}
}

func TestCheckReportsIncludeEveryScenario(t *testing.T) {
	r := multiCheck()
	var out bytes.Buffer
	renderCheck(&out, r)
	for _, want := range []string{"check: 1 of 3 scenarios FAILED", `warning: scenario "new_*" is only in the branch`, "scenario cancel: CHANGED behavior", "scenario book: same behavior", "scenario failed | *odd*: FAILED",
		"error (scenario_timeout): failure in", "forks kept: check-random-3-base, check-random-3-branch", "base    scenario ok"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	renderCheckMarkdown(&out, r)
	s := out.String()
	for _, want := range []string{"**Check incomplete.**", "3 scenarios: 1 changed, 1 failed.", "- Warning: scenario &#34;new\\_\\*&#34; is only in the branch", "| cancel | Behavior changed | base 0, branch 0 |", "| failed &#124; \\*odd\\* | Error: scenario\\_timeout | base 0, branch none |",
		"## Scenario: cancel", "## Scenario: book", "### Database", "### Warnings", "branch: the app died", "**Error: scenario\\_timeout.**", "Scenario exits: base **0**, branch none."} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q:\n%s", want, s)
		}
	}

	if strings.Contains(s, "generated-path") || strings.Contains(s, "check-random") || strings.Contains(s, "\n## Database") {
		t.Fatal(s)
	}

	failed := engine.ScenarioCheckResult{Name: "auto", Changed: true, Base: &engine.RunResult{OK: true}, Branch: &engine.RunResult{OK: true}, Control: &engine.RunResult{},
		Diff: &diff.Report{}, Error: &engine.Error{Code: "app_exited"}, Kept: true, Forks: []string{"x"}}
	controlled := &engine.CheckResult{ControlMode: engine.ControlAuto, Scenarios: []engine.ScenarioCheckResult{failed, r.Scenarios[1]}}
	out.Reset()
	renderCheckMarkdown(&out, controlled)
	text := out.String()
	out.Reset()
	renderCheck(&out, controlled)
	if strings.Contains(text, "verdict is the same without") || strings.Contains(out.String(), "verdict is the same without") || !strings.Contains(text, "control **0**") {
		t.Fatalf("failed control:\n%s\n%s", text, out.String())
	}

	if r.Scenarios[0].Diff.Warnings[0] != "fork check-random-cancel-branch: the app died during 1 of its runs, so they may be incomplete" {
		t.Fatal("renderer modified the report")
	}
}

func TestCheckReportsExpectationsPerScenario(t *testing.T) {
	finding := diff.Finding{Section: "scenario", Difference: map[string]any{"a": map[string]any{"ok": true, "exit_code": 0}, "b": map[string]any{"ok": false, "exit_code": 1}}}
	unmet := diff.UnmetExpectation{Expectation: "everywhere", Section: "scenario", Match: finding.Difference, Remaining: 1, Reason: "no matching difference"}
	share := &diff.ExpectationResult{Expected: []diff.ExpectedFinding{}, Unexpected: []diff.Finding{finding}, Unmet: []diff.UnmetExpectation{}}
	tagged := finding
	tagged.Scenario = "cancel"
	r := &engine.CheckResult{Changed: true, Expectations: &diff.ExpectationResult{Unexpected: []diff.Finding{tagged}, Unmet: []diff.UnmetExpectation{unmet}}, Scenarios: []engine.ScenarioCheckResult{
		{Name: "cancel", Changed: true, Base: &engine.RunResult{OK: true}, Branch: &engine.RunResult{ExitCode: 1}, Diff: &diff.Report{Equal: true, Expectations: share}, Expectations: share},
		{Name: "book", Base: &engine.RunResult{}, Branch: &engine.RunResult{}, Diff: &diff.Report{Equal: true, Expectations: &diff.ExpectationResult{AsExpected: true}}, Expectations: &diff.ExpectationResult{AsExpected: true}},
	}}
	var out bytes.Buffer
	renderCheckMarkdown(&out, r)
	s := out.String()
	for _, want := range []string{"**Unexpected behavior.**", "| cancel | Unexpected |", "| book | As expected |", "## Unmet expectations\n\n1 unmet, not limited to a scenario.",
		"## Scenario: cancel\n\n**Unexpected behavior.**", "### Unexpected changes", "## Scenario: book\n\n**Behavior as expected.**"} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q:\n%s", want, s)
		}
	}
	out.Reset()
	renderCheck(&out, r)
	for _, want := range []string{"check: UNEXPECTED behavior", "unmet expectation everywhere: scenario", "scenario cancel: UNEXPECTED behavior", "scenario book: behavior as expected"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q:\n%s", want, out.String())
		}
	}
}

func TestMultiCheckMarkdownGolden(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "refund.json"))
	if err != nil {
		t.Fatal(err)
	}
	var report diff.Report
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&report); err != nil {
		t.Fatal(err)
	}
	r := &engine.CheckResult{Changed: true, ControlMode: engine.ControlOff, Scenarios: []engine.ScenarioCheckResult{
		{Name: "default", Changed: true, Base: &engine.RunResult{}, Branch: &engine.RunResult{}, Diff: &report},
		{Name: "double-booking", Base: &engine.RunResult{}, Branch: &engine.RunResult{}, Diff: &diff.Report{Equal: true}},
	}}
	var out bytes.Buffer
	renderCheckMarkdown(&out, r)
	path := filepath.Join("testdata", "multi-check.md")
	if os.Getenv("DOPPEL_UPDATE_REPORT_FIXTURES") == "1" {
		if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want := readGolden(t, path)
	if out.String() != string(want) {
		t.Fatalf("Markdown differs from %s:\n%s", path, out.String())
	}
}

func TestCheckTextIncludesCostSummary(t *testing.T) {
	r := &engine.CheckResult{
		ControlMode: engine.ControlOff,
		Base:        &engine.RunResult{OK: true, CodeDir: "/base", Cost: &engine.RunCost{Timings: engine.RunTimings{WaitMS: 25}}},
		Branch:      &engine.RunResult{OK: true, CodeDir: "/branch"},
		Diff:        &diff.Report{Equal: true},
		Cost:        &engine.CheckCost{ForksCreated: 2, PooledForks: 1, CloneMethod: "copy", PeakDiskBytes: 4096},
	}
	var out bytes.Buffer
	renderCheck(&out, r)
	s := out.String()
	for _, want := range []string{"cost: 2 forks (1 pooled, copy), peak disk 4.0 KiB", "wait 25ms"} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in check output:\n%s", want, s)
		}
	}
}

func TestReportsSayWhenExpectedBehaviorIsNotFullyTested(t *testing.T) {
	t.Parallel()
	expected := &diff.ExpectationResult{AsExpected: true}
	r := &engine.CheckResult{ControlMode: engine.ControlOff, Scenarios: []engine.ScenarioCheckResult{
		{Name: "book", Base: &engine.RunResult{OK: true}, Branch: &engine.RunResult{OK: true}, Diff: &diff.Report{Equal: true}, StillClock: &engine.StillClock{Reason: "a run did not finish"}, Expectations: expected},
		{Name: "cancel", Base: &engine.RunResult{OK: true}, Branch: &engine.RunResult{OK: true}, Diff: &diff.Report{Equal: true}, StillClock: &engine.StillClock{Compared: true}, Expectations: expected},
	}, Expectations: expected}
	for name, render := range map[string]func(io.Writer, *engine.CheckResult){"text": renderCheck, "markdown": renderCheckMarkdown} {
		var out bytes.Buffer
		render(&out, r)
		if n := strings.Count(out.String(), "same-second bugs were NOT tested"); n < 2 {
			t.Errorf("%s: want it in the overall verdict and the scenario's: %d\n%s", name, n, out.String())
		}
	}
}
