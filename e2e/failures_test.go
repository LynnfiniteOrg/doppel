package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type failedCheckOut struct {
	Error struct{ Code, Message string }
	Check checkOut
}

func TestCheckFailedRuns(t *testing.T) {
	t.Parallel()
	server := filepath.Join("failures", "server.mjs")
	base := fixtureApp(t, "failures", "", "", "")
	same := fixtureApp(t, "failures", "", "", "")
	changed := fixtureApp(t, "failures", "", "", "")
	replaceIn(t, filepath.Join(changed, server), `"first draft"`, `"second draft"`)
	report := fixtureApp(t, "failures", "", "", "")
	replaceIn(t, filepath.Join(report, server), `if (req.url === "/report") return send(200, LATEST);`, `if (req.url === "/report") return send(200, "changed report");`)
	e := &env{t: t, b: backend{"sqlite", "doppel.failures.json"}, app: base, store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")

	failed := func(t *testing.T, code string, e *env, args ...string) checkOut {
		t.Helper()
		out, exit := e.doppel(append([]string{"check"}, args...)...)
		var got failedCheckOut
		if err := json.Unmarshal(out, &got); err != nil || exit != 2 || got.Error.Code != code {
			t.Fatalf("check %v: exit %d, want 2 and %s: %s", args, exit, code, out)
		}
		if !strings.Contains(strings.Join(got.Check.Warnings, "\n"), got.Check.Scenarios[0].Name) {
			t.Fatalf("top-level warnings do not name the failure: %q", got.Check.Warnings)
		}
		return got.Check
	}
	warned := func(t *testing.T, want string, args ...string) {
		t.Helper()
		got := strings.Join(e.check(0, args...).Warnings, "\n")
		if want == "" && got != "" || !strings.Contains(got, want) {
			t.Fatalf("check %v: warnings %q, want %q", args, got, want)
		}
	}
	text := func(t *testing.T, e *env, want, without []string, args ...string) {
		t.Helper()
		out, exit := e.checkText(args...)
		if exit != 2 {
			t.Fatalf("check %v: exit %d: %s", args, exit, out)
		}
		for _, s := range want {
			if !strings.Contains(out, s) {
				t.Errorf("check %v: missing %q:\n%s", args, s, out)
			}
		}
		for _, s := range append(without, "same behavior", "Same behavior", "did the same thing") {
			if strings.Contains(out, s) {
				t.Errorf("check %v: unwanted %q:\n%s", args, s, out)
			}
		}
	}

	t.Run("both sides fail", func(t *testing.T) {
		failed(t, "scenario_failed", e, "--code", same, "--scenario", "crash")
		text(t, e, []string{"check: FAILED", "helper is not a function"}, nil, "--code", same, "--scenario", "crash")
		text(t, e, []string{"**Check incomplete (`scenario_failed`).**"}, nil, "--code", same, "--scenario", "crash", "--format", "markdown")
	})
	t.Run("one of several fails", func(t *testing.T) {
		got := failed(t, "scenario_failed", e, "--code", same, "--scenario", "crash", "--scenario", "good")
		if len(got.Scenarios) != 2 {
			t.Fatalf("want both scenarios reported: %+v", got.Scenarios)
		}
		for _, format := range []string{"text", "markdown"} {
			out, _ := e.checkText("--code", same, "--scenario", "crash", "--scenario", "good", "--format", format)
			mark := map[string]string{"text": "scenario good:", "markdown": "| good |"}[format]
			crash, good, found := strings.Cut(out, mark)
			if !found || strings.Contains(strings.ToLower(crash), "same behavior") || !strings.Contains(strings.ToLower(good), "same behavior") {
				t.Fatalf("only the good scenario may report the same behavior:\n%s", out)
			}
		}
	})
	t.Run("an approval can't pass a failed scenario", func(t *testing.T) {
		expect := filepath.Join(t.TempDir(), "expect.json")
		if err := os.WriteFile(expect, []byte(`{"expect": []}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := failed(t, "scenario_failed", e, "--code", same, "--scenario", "crash", "--expect", expect); got.Expectations != nil {
			t.Fatalf("nothing was compared, so nothing can be as expected: %+v", got.Expectations)
		}
	})
	t.Run("a healthy scenario isn't blamed for the failed one", func(t *testing.T) {
		expect := filepath.Join(t.TempDir(), "expect.json")
		if err := os.WriteFile(expect, []byte(`{"expect": [{"scenario": "crash", "section": "responses", "match": {"change": "changed", "a": {"method": "GET", "path": "/latest"}, "b": {"method": "GET", "path": "/latest"}, "fields": [{"path": "response", "a": "x", "b": "y"}]}}]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		got := failed(t, "scenario_failed", e, "--code", same, "--scenario", "crash", "--scenario", "good", "--expect", expect)
		if good := got.Scenarios[1].Expectations; got.Expectations == nil || got.Expectations.AsExpected || good == nil || !good.AsExpected {
			t.Fatalf("overall %+v, good %+v", got.Expectations, good)
		}
	})
	t.Run("a scenario meant to fail", func(t *testing.T) {
		warned(t, "", "--code", same, "--scenario", "refuses")
	})
	t.Run("only errors", func(t *testing.T) {
		warned(t, "GET /note returned 404", "--code", same, "--scenario", "missing")
	})
	t.Run("a login expires before the changed response", func(t *testing.T) {
		got := e.check(1, "--code", report, "--scenario", "expired")
		if len(got.Diff.Responses) != 1 || got.Diff.Responses[0]["clock"] != "still" || !strings.Contains(strings.Join(got.Warnings, "\n"), "may have outlived its login: in both checkouts, POST /notes returned 401") {
			t.Fatalf("want the warning, and the changed response from the run where the login lasts: %q %+v", got.Warnings, got.Diff)
		}
	})
	t.Run("logging out on purpose", func(t *testing.T) {
		warned(t, "", "--code", same, "--scenario", "logout")
	})
	t.Run("the branch fixes the scenario", func(t *testing.T) {
		got := e.check(1, "--code", changed, "--scenario", "fixed")
		if !strings.Contains(strings.Join(got.Warnings, "\n"), "failed in base (exit 1) and passed in branch") {
			t.Fatalf("warnings: %q", got.Warnings)
		}
	})
	t.Run("the control run fails", func(t *testing.T) {
		fresh := func() (*env, string) {
			runs, err := json.Marshal(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			apps := []string{fixtureApp(t, "failures", "", "", ""), fixtureApp(t, "failures", "", "", "")}
			for _, app := range apps {
				replaceIn(t, filepath.Join(app, "failures", "scenario.mjs"), `"runs"`, string(runs))
				replaceIn(t, filepath.Join(app, "doppel.failures.json"), `"name": "failures",`, `"name": "failures", "clock_step": "1s",`)
			}
			replaceIn(t, filepath.Join(apps[0], server), "LATEST_IN_CONTROL = LATEST", `LATEST_IN_CONTROL = "third draft"`)
			replaceIn(t, filepath.Join(apps[1], server), `"first draft"`, `"second draft"`)
			return &env{t: t, b: e.b, app: apps[0], store: filepath.Join(t.TempDir(), "store")}, apps[1]
		}
		e, branch := fresh()
		got := failed(t, "control_failed", e, "--code", branch, "--scenario", "flaky", "--control=auto")
		if got.Diff == nil || len(got.Diff.Responses) != 1 || len(got.Diff.Noise) != 0 {
			t.Fatalf("a failed control must not hide the change: %+v", got.Diff)
		}
		for _, format := range []string{"text", "markdown"} {
			e, branch := fresh()
			text(t, e, []string{"control"}, []string{"check: CHANGED", "**Behavior changed.**", "learned no", "No ignorable noise"}, "--code", branch, "--scenario", "flaky", "--control=auto", "--format", format)
		}
		for _, control := range []string{"--control", "--control=auto"} {
			e, branch := fresh()
			text(t, e, []string{"the control run of the base code failed", "control did not finish", "second draft"}, []string{"**Behavior changed.**", "No ignorable noise"}, "--code", branch, "--scenario", "stuck", control, "--format", "markdown")
		}
	})
	t.Run("saved forks", func(t *testing.T) {
		for _, fork := range []string{"a", "b"} {
			e.fork("base", fork)
			if out, exit := e.doppel("run", fork, "--scenario", "crash"); exit != 1 {
				t.Fatalf("run: exit %d: %s", exit, out)
			}
		}
		d := e.diff("a", "b")
		if got := strings.Join(d.Warnings, "\n"); !strings.Contains(got, "fork a: the scenario failed in 1 of its 1 runs") || !strings.Contains(got, "fork b:") {
			t.Fatalf("warnings: %q", got)
		}
	})
}
