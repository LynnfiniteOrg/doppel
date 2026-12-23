package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
)

func blockedRun(calls map[string]int, hosts ...string) *engine.RunResult {
	total := 0
	for _, n := range calls {
		total += n
	}
	return &engine.RunResult{OK: true, Calls: map[string]int{"blocked": total}, BlockedHosts: hosts, BlockedCalls: calls}
}

func blockedScenario(name string, base, branch *engine.RunResult, d *diff.Report) engine.ScenarioCheckResult {
	return engine.ScenarioCheckResult{Name: name, Base: base, Branch: branch, Diff: d, Changed: !d.Equal}
}

func blockedCheck(scenarios ...engine.ScenarioCheckResult) *engine.CheckResult {
	r := &engine.CheckResult{ControlMode: engine.ControlOff, Scenarios: scenarios}
	for _, s := range scenarios {
		r.Changed = r.Changed || s.Changed
	}
	if len(scenarios) == 1 {
		s := scenarios[0]
		r.Base, r.Branch, r.Diff, r.Expectations = s.Base, s.Branch, s.Diff, s.Expectations
	}
	return r
}

func rendered(render func(io.Writer, *engine.CheckResult), r *engine.CheckResult) string {
	var out bytes.Buffer
	render(&out, r)
	return out.String()
}

func wantOnce(t *testing.T, s string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if n := strings.Count(s, want); n != 1 {
			t.Fatalf("want %q once, got %d:\n%s", want, n, s)
		}
	}
}

func TestCheckNamesBlockedHostsWhenBehaviorIsTheSame(t *testing.T) {
	bank, maps := "api.bank.example:443", "maps.example:8080"
	r := blockedCheck(blockedScenario("default",
		blockedRun(map[string]int{bank: 1, maps: 1}, bank, maps),
		blockedRun(map[string]int{bank: 1, maps: 3}, bank, maps), &diff.Report{Equal: true}))
	wantOnce(t, rendered(renderCheck, r), "check: same behavior",
		"  blocked calls to hosts doppel doesn't fake: api.bank.example:443 (1 call), maps.example:8080 (base 1 call, branch 3)\n    doppel can miss a change",
		"wasn't tested", "(see docs/fakes/http.md)")
	wantOnce(t, rendered(renderCheckMarkdown, r), "**Same behavior.**",
		"\n\n**Blocked calls to hosts doppel doesn't fake:** `api.bank.example:443` (1 call), `maps.example:8080` (base 1 call, branch 3).\n\ndoppel can miss a change",
		"`fakes.http` (see `docs/fakes/http.md`)")
	if checkExit(r) != ExitOK {
		t.Fatal("blocked hosts changed the exit code")
	}
}

func TestCheckWithoutBlockedHostsSaysNothing(t *testing.T) {
	same := &diff.Report{Equal: true}
	one := blockedScenario("a", blockedRun(nil), blockedRun(nil), same)
	for _, r := range []*engine.CheckResult{blockedCheck(one), blockedCheck(one, one)} {
		for _, render := range []func(io.Writer, *engine.CheckResult){renderCheck, renderCheckMarkdown} {
			if s := rendered(render, r); strings.Contains(s, "locked calls to hosts") || strings.Contains(s, "fakes.http") {
				t.Fatal(s)
			}
		}
	}
}

func TestCheckListsBlockedHostsByScenarioAndExplainsOnce(t *testing.T) {
	host := "api.bank.example:443"
	same := &diff.Report{Equal: true}
	failed := blockedScenario("failed", blockedRun(map[string]int{host: 4}, host), nil, same)
	failed.Error = &engine.Error{Code: "scenario_timeout"}
	r := blockedCheck(
		blockedScenario("book", blockedRun(map[string]int{host: 1}, host), blockedRun(map[string]int{host: 1}, host), same),
		blockedScenario("cancel", blockedRun(map[string]int{host: 2}, host), blockedRun(map[string]int{host: 2}, host), same),
		blockedScenario("quiet", blockedRun(nil), blockedRun(nil), same), failed)
	for _, s := range []string{rendered(renderCheck, r), rendered(renderCheckMarkdown, r)} {
		wantOnce(t, s, "listed by scenario below", "doppel can miss a change", "(1 call)", "(2 calls)", "(base 4 calls)")
		if n := strings.Count(s, host); n != 3 {
			t.Fatalf("%s named %d times:\n%s", host, n, s)
		}
	}
}

func TestCheckLeavesOutBlockedHostsTheDiffAlreadyLists(t *testing.T) {
	bank, ads := "api.bank.example:443", "ads.example:443"
	call := map[string]any{"method": "CONNECT", "host": ads}
	base, branch := blockedRun(map[string]int{bank: 1}, bank), blockedRun(map[string]int{ads: 1, bank: 1}, ads, bank)
	finding := diff.Finding{Section: "blocked", Difference: map[string]any{"change": "only_in_b", "a": nil, "b": call}}
	for name, d := range map[string]*diff.Report{
		"plain":      {Blocked: []diff.ItemDiff{{Change: "only_in_b", B: call}}},
		"unexpected": {Expectations: &diff.ExpectationResult{Unexpected: []diff.Finding{finding}}},
		"expected":   {Expectations: &diff.ExpectationResult{AsExpected: true, Expected: []diff.ExpectedFinding{{Expectation: "ads", Finding: finding}}}},
	} {
		t.Run(name, func(t *testing.T) {
			s := blockedScenario("default", base, branch, d)
			s.Expectations = d.Expectations
			r := blockedCheck(s)
			wantOnce(t, rendered(renderCheck, r), "doesn't fake: api.bank.example:443 (1 call)\n")
			wantOnce(t, rendered(renderCheckMarkdown, r), "doesn't fake:** `api.bank.example:443` (1 call).\n")
			s.Base, s.Branch = blockedRun(nil), blockedRun(map[string]int{ads: 1}, ads)
			if text := rendered(renderCheck, blockedCheck(s)); strings.Contains(text, "doppel can miss a change") {
				t.Fatalf("repeated a listed host:\n%s", text)
			}
		})
	}
}

func TestCheckNamesAFewBlockedHostsAndCountsTheRest(t *testing.T) {
	calls := map[string]int{}
	var hosts []string
	for i := range 40 {
		host := fmt.Sprintf("h%02d.example:443", i)
		hosts, calls[host] = append(hosts, host), 1
	}
	run := blockedRun(calls, hosts...)
	r := blockedCheck(blockedScenario("default", run, run, &diff.Report{Equal: true}))
	for _, s := range []string{rendered(renderCheck, r), rendered(renderCheckMarkdown, r)} {
		wantOnce(t, s, "h04.example:443", ", and 35 more (blocked_hosts in the JSON output has them all)")
		if strings.Contains(s, "h05.example") {
			t.Fatal(s)
		}
	}
}

func TestCheckShowsOddBlockedHostNamesLiterally(t *testing.T) {
	for host, want := range map[string]string{
		"_a_*b*~~c~~<i>:443": "`_a_*b*~~c~~<i>:443` (1 call)",
		"a`b``c:443":         "``` a`b``c:443 ``` (1 call)",
		"a\x1b[31m\nb:443":   "`a\\x1b[31m\\x0ab:443` (1 call)",
	} {
		run := blockedRun(map[string]int{host: 1}, host)
		r := blockedCheck(blockedScenario("default", run, run, &diff.Report{Equal: true}))
		wantOnce(t, rendered(renderCheckMarkdown, r), want)
		if s := rendered(renderCheck, r); strings.Contains(s, "\x1b") {
			t.Fatalf("control character in %q", s)
		}
	}
}

func TestSavedCheckResultStillNamesBlockedHosts(t *testing.T) {
	a, b := "a.example:443", "b.example:443"
	for _, tc := range []struct {
		run  *engine.RunResult
		want string
	}{
		{blockedRun(map[string]int{a: 2}, a), "doesn't fake: a.example:443 (2 calls)\n"},
		{blockedRun(map[string]int{a: 2, b: 1}, a, b), "doesn't fake: a.example:443, b.example:443\n"},
	} {
		data, err := json.Marshal(blockedCheck(blockedScenario("default", tc.run, tc.run, &diff.Report{Equal: true})))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "BlockedCalls") || strings.Contains(string(data), "blocked_calls") {
			t.Fatalf("JSON has a new field: %s", data)
		}
		var saved engine.CheckResult
		if err := json.Unmarshal(data, &saved); err != nil {
			t.Fatal(err)
		}
		wantOnce(t, rendered(renderCheck, &saved), tc.want)
	}
}
