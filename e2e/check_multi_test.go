package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/inputs"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func editCheckConfig(t *testing.T, dir, file string, edit func(map[string]any)) {
	t.Helper()
	path := filepath.Join(dir, file)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	edit(cfg)
	data, err = json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

const refundBug = `await stripe.refunds.create({ payment_intent: String(booking.payment_intent_id) });`

func (e *env) checkText(args ...string) (string, int) {
	e.t.Helper()
	cmd := exec.Command(bin, append(append([]string{"check"}, args...), "--config", filepath.Join(e.app, e.b.config), "--store", e.store)...)
	out, err := cmd.Output()
	code := 0
	if ex, ok := err.(*exec.ExitError); ok {
		code = ex.ExitCode()
	} else if err != nil {
		e.t.Fatal(err)
	}
	return string(out), code
}

func TestCheckAllScenarios(t *testing.T) {
	t.Parallel()
	forBackends(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)
		c := e.check(0, "--code", appCopy(t, "", "", ""), "--scenario", "all", "--parallel", "2", "--keep")
		if c.Changed || len(c.Scenarios) != 2 || c.Scenarios[0].Name != "default" || c.Scenarios[1].Name != "double-booking" || len(c.Forks) != 8 || !c.Kept {
			t.Fatalf("all: %+v", c)
		}
		if c.Base != nil || c.Branch != nil || c.Diff != nil || c.Control != nil {
			t.Fatalf("a check of several scenarios leaves the single-scenario fields to each scenario: %+v", c)
		}
		users := map[string]int{"default": 2001, "double-booking": 2002}
		for _, s := range c.Scenarios {
			if s.Changed || s.Error != nil || s.Diff == nil || !s.Diff.Equal || !s.Base.OK || !s.Branch.OK || !s.Kept || len(s.Forks) != 4 {
				t.Fatalf("%+v", s)
			}
			if !strings.Contains(s.Forks[0], "-"+s.Name+"-base") || s.Base.Fork != s.Forks[0] || s.Branch.Fork != s.Forks[1] {
				t.Fatalf("forks are named after their scenario: %v", s.Forks)
			}
			for _, fork := range s.Forks {
				for _, table := range e.dump(filepath.Join(e.store, "forks", fork, "state")) {
					if table.Name == "users" && len(table.Rows) != users[s.Name] {
						t.Fatalf("scenario %s saw another scenario's writes: %d users", s.Name, len(table.Rows))
					}
				}
			}
		}
		e.ok(nil, append([]string{"rm"}, c.Forks...)...)

		c = e.check(1, "--code", appCopy(t, "src/server.ts", refundBug, ""), "--scenario=all")
		if !c.Changed || len(c.Scenarios) != 2 || c.Kept {
			t.Fatalf("bug: %+v", c)
		}
		if s := c.Scenarios[1]; s.Name != "double-booking" || s.Changed || !s.Diff.Equal {
			t.Fatalf("the scenario that never cancels changed: %+v", s)
		}
		s := c.Scenarios[0]
		d := s.Diff
		if !s.Changed || d.Equal || len(d.Database)+len(d.Files)+len(d.Responses)+len(d.Blocked)+len(d.Setup) != 0 || len(d.Calls) != 2 || len(d.Emails) != 1 {
			t.Fatalf("want only the refund call, its webhook and its email: %+v", d)
		}
		refund, _ := d.Calls[0]["a"].(map[string]any)
		webhook, _ := d.Calls[1]["a"].(map[string]any)
		event, _ := webhook["request"].(map[string]any)
		email, _ := d.Emails[0]["a"].(map[string]any)
		if refund["path"] != "/v1/refunds" || event["type"] != "charge.refunded" || email["subject"] != "Refund issued" {
			t.Fatalf("unexpected differences: %+v", d)
		}
		if f := e.forks(); len(f) != 0 {
			t.Fatalf("successful checks left forks: %v", f)
		}
	})
}

func TestCheckMultiErrorKeepsOtherResults(t *testing.T) {
	t.Parallel()
	b := backends[0]
	e := newEnv(t, b)
	bug := appCopy(t, "src/server.ts", refundBug, "")
	editCheckConfig(t, bug, b.config, func(c map[string]any) {
		c["scenarios"].(map[string]any)["double-booking"].(map[string]any)["timeout"] = "1ms"
	})
	out, exit := e.doppel("check", "--code", bug, "--scenario", "all", "--parallel", "2")
	var got struct {
		Error struct{ Code, Message string }
		Check checkOut
	}
	if err := json.Unmarshal(out, &got); err != nil || exit != 2 || got.Error.Code != "scenario_timeout" || !strings.HasPrefix(got.Error.Message, `scenario "double-booking": `) {
		t.Fatalf("exit %d: %s", exit, out)
	}
	if !got.Check.Changed || !got.Check.Kept || len(got.Check.Scenarios) != 2 {
		t.Fatalf("partial check: %s", out)
	}
	for _, s := range got.Check.Scenarios {
		if s.Name == "default" {
			if s.Error != nil || !s.Changed || s.Diff == nil || s.Kept {
				t.Fatalf("lost the completed scenario's result: %s", out)
			}
		} else if s.Error == nil || s.Error.Code != "scenario_timeout" || !s.Kept || len(s.Forks) != 2 || s.Base == nil || !s.Base.OK || s.Branch == nil || s.Branch.Dir == "" {
			t.Fatalf("lost the failed scenario's result: %s", out)
		}
	}
	if f := e.forks(); len(f) != 2 {
		t.Fatalf("only the failed pair should remain: %v", f)
	}
	out, _ = e.doppel("check", "--code", bug, "--scenario", "all", "--keep")
	if err := json.Unmarshal(out, &got); err != nil || len(got.Check.Forks) != 6 || !got.Check.Scenarios[0].Kept || !got.Check.Scenarios[1].Kept {
		t.Fatalf("--keep: %s", out)
	}
	if f := e.forks(); len(f) != 8 {
		t.Fatalf("--keep should leave every fork: %v", f)
	}
	for _, format := range []string{"text", "markdown"} {
		data, code := e.checkText("--code", bug, "--scenario", "all", "--parallel", "2", "--format", format)
		data = strings.ReplaceAll(data, `\_`, "_")
		if code != 2 || !strings.Contains(data, "default") || !strings.Contains(data, "Refund issued") || !strings.Contains(data, "double-booking") || !strings.Contains(data, "scenario_timeout") {
			t.Fatalf("%s: exit %d: %s", format, code, data)
		}
	}
	editCheckConfig(t, bug, b.config, func(c map[string]any) {
		c["scenarios"] = map[string]any{"other": c["scenarios"].(map[string]any)["default"]}
	})
	before := len(e.forks())
	v := e.expectError("scenario_not_found", "check", "--code", bug, "--scenario", "all")
	if !strings.Contains(v.Error.Message, "(1 more scenarios failed") {
		t.Fatalf("the error should say more scenarios failed: %s", v.Error.Message)
	}
	if f := e.forks(); len(f) != before {
		t.Fatalf("scenarios the branch lacks made forks: %v", f)
	}
}

func TestCheckScenarioFlagsAndBaseSelection(t *testing.T) {
	t.Parallel()
	e := newEnv(t, backends[0])
	for _, args := range [][]string{{"--scenario", "absent"}, {"--scenario", "all", "--scenario", "default"}, {"--parallel", "0"}} {
		code := "usage"
		if args[1] == "absent" {
			code = "scenario_not_found"
		}
		e.expectError(code, append([]string{"check", "--code", e.app}, args...)...)
		if _, err := os.Stat(e.store); !os.IsNotExist(err) {
			t.Fatalf("an invalid selection created the store: %v", err)
		}
	}
	base := appCopy(t, "", "", "")
	editCheckConfig(t, base, e.b.config, func(c map[string]any) { delete(c["scenarios"].(map[string]any), "default") })
	c := e.check(0, "--base", base, "--code", e.app, "--scenario", "all")
	if len(c.Scenarios) != 1 || c.Scenarios[0].Name != "double-booking" || len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], `"default" is only in the branch`) {
		t.Fatalf("all must use the base's config: %+v", c)
	}
	if c.Base == nil || c.Diff == nil || !c.Diff.Equal {
		t.Fatalf("all of one scenario keeps the single-scenario fields: %+v", c)
	}
	c = e.check(0, "--code", e.app, "--scenario=double-booking", "--scenario", "default", "--scenario", "double-booking", "--parallel", "1")
	if len(c.Scenarios) != 2 || c.Scenarios[0].Name != "double-booking" || c.Scenarios[1].Name != "default" || len(c.Forks) != 8 || c.Kept {
		t.Fatalf("scenarios run in the order given, once each: %+v", c)
	}
	if f := e.forks(); len(f) != 0 {
		t.Fatalf("forks left: %v", f)
	}
	if c := e.check(0, "--code", e.app, "--scenario", ""); len(c.Scenarios) != 1 || c.Scenarios[0].Name != "default" || c.Base == nil {
		t.Fatalf("%+v", c)
	}
}

func TestCheckMultiSetupCheckoutSafety(t *testing.T) {
	t.Parallel()
	b := backends[0]
	e := newEnv(t, b)
	editCheckConfig(t, e.app, b.config, func(c map[string]any) {
		c["run"] = map[string]any{"setup": [][]string{{"node", "build.cjs"}}}
	})
	setup := `const fs = require("node:fs");
if (fs.readdirSync(".").some(f => f.startsWith("active-app-"))) throw new Error("setup overlaps an app");
const fd = fs.openSync("build.lock", "wx");
setTimeout(() => { fs.closeSync(fd); fs.unlinkSync("build.lock"); }, 100);`
	if err := os.WriteFile(filepath.Join(e.app, "build.cjs"), []byte(setup), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(e.app, "src", "server.ts")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	prelude := `import * as safetyFS from "node:fs";
if (safetyFS.existsSync("build.lock")) throw new Error("app overlaps a setup");
const safetyMarker = "active-app-" + process.env.DOPPEL_FORK;
safetyFS.writeFileSync(safetyMarker, "running");
safetyFS.appendFileSync("apps.log", safetyFS.readdirSync(".").filter(f => f.startsWith("active-app-")).length + "\n");
process.on("SIGTERM", () => { safetyFS.unlinkSync(safetyMarker); process.exit(0); });
`
	if err := os.WriteFile(path, append([]byte(prelude), data...), 0o644); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	symlink.Make(t, e.app, alias)
	other := filepath.Join(t.TempDir(), "other")
	if err := copyApp(e.app, other, depsFor(t)); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--code", alias}, {"--code", other, "--control"}} {
		logPath := filepath.Join(e.app, "apps.log")
		os.Remove(logPath)
		c := e.check(0, append(args, "--scenario", "all", "--parallel", "2")...)
		for _, s := range c.Scenarios {
			if s.Error != nil || s.Changed || !s.Base.OK || !s.Branch.OK || (len(args) == 3 && (s.Control == nil || !s.Control.OK)) {
				t.Fatalf("checkout safety: %+v", s)
			}
		}
		log, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		overlapped := false
		for _, line := range strings.Fields(string(log)) {
			n, err := strconv.Atoi(line)
			if err != nil {
				t.Fatalf("apps.log: %q", log)
			}
			overlapped = overlapped || n >= 2
		}
		if !overlapped {
			t.Fatalf("%v: apps from one checkout never ran side by side: %q", args, log)
		}
	}
}

func TestCheckMultiParallelWallTime(t *testing.T) {
	e := newEnv(t, backends[0])
	e.snapshot("base")
	const n = 4
	editCheckConfig(t, e.app, e.b.config, func(c map[string]any) {
		scenarios := map[string]any{}
		for i := range n {
			scenarios[fmt.Sprintf("slow-%d", i)] = map[string]any{"command": []string{"node", "--experimental-strip-types", "--experimental-sqlite", "--no-warnings", "slow.ts"}, "env": map[string]string{"APP_URL": "${DOPPEL_APP_URL}"}}
		}
		c["scenarios"] = scenarios
	})
	script := `import * as fs from "node:fs";
fs.appendFileSync("overlap.jsonl", JSON.stringify({event:1})+"\n");
try {
  await new Promise(resolve => setTimeout(resolve, 1500));
  await import("./scenario.ts");
} finally {
  fs.appendFileSync("overlap.jsonl", JSON.stringify({event:-1})+"\n");
}
`
	if err := os.WriteFile(filepath.Join(e.app, "slow.ts"), []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	e.check(0, "--code", e.app, "--scenario", "slow-0")
	one := time.Since(start)
	if err := os.WriteFile(filepath.Join(e.app, "overlap.jsonl"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	c := e.check(0, "--code", e.app, "--scenario", "all", "--parallel", "2")
	all := time.Since(start)
	t.Logf("%d scenarios, 2 at a time: %s; one scenario: %s", n, all, one)
	if len(c.Scenarios) != n || all >= one*n*85/100 {
		t.Fatalf("%d scenarios took %s, one took %s: want clearly less than %d times one", n, all, one, n)
	}
	data, err := os.ReadFile(filepath.Join(e.app, "overlap.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	active, peak := 0, 0
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var event struct{ Event int }
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		active += event.Event
		peak = max(peak, active)
	}
	if active != 0 || peak != 8 {
		t.Fatalf("want 2 scenarios at a time, base and branch together under both clocks: %d still running, %d at most", active, peak)
	}
	if f := e.forks(); len(f) != 0 {
		t.Fatalf("forks left: %v", f)
	}
}

func TestCheckAllCommandAndReplayScenarios(t *testing.T) {
	t.Parallel()
	b := backends[0]
	e := newEnv(t, b)
	file := `{"version":1,"steps":[{"method":"GET","path":"/slots","status":200}]}`
	if err := os.WriteFile(filepath.Join(e.app, "slots.json"), []byte(file), 0o644); err != nil {
		t.Fatal(err)
	}
	editCheckConfig(t, e.app, b.config, func(c map[string]any) {
		c["scenarios"].(map[string]any)["replay"] = map[string]string{"replay": "slots.json"}
	})
	c := e.check(0, "--code", e.app, "--scenario", "all", "--parallel", "3")
	if len(c.Scenarios) != 3 || c.Scenarios[2].Name != "replay" || !c.Scenarios[2].Base.OK || !c.Scenarios[2].Diff.Equal {
		t.Fatalf("all left out the replay scenario: %+v", c)
	}
	var previous string
	for range 2 {
		report, code := e.checkText("--code", e.app, "--scenario", "all", "--parallel", "3", "--format", "markdown")
		if code != 0 || !strings.Contains(report, "## Scenario: replay") || !strings.Contains(report, "| double-booking | Same behavior | base 0, branch 0 |") || (previous != "" && report != previous) {
			t.Fatalf("unstable multi-scenario Markdown (exit %d): %s", code, report)
		}
		previous = report
	}
}

func TestCheckMultiControlAndExpect(t *testing.T) {
	t.Parallel()
	e := newEnv(t, backends[0])
	c := e.check(0, "--code", appCopy(t, "", "", ""), "--scenario", "all", "--control", "--parallel", "1")
	if c.ControlMode != "always" || len(c.Forks) != 10 {
		t.Fatalf("a control per scenario: %+v", c)
	}
	if first, second := c.Scenarios[0].Control, c.Scenarios[1].Base; second.StartedAt.Before(first.StartedAt.Add(time.Duration(first.DurationMS) * time.Millisecond)) {
		t.Fatalf("the second scenario started at %s, before the first's control ended (%s + %dms)", second.StartedAt, first.StartedAt, first.DurationMS)
	}
	for _, s := range c.Scenarios {
		if s.Control == nil || !s.Control.OK || s.Control.CodeDir != s.Base.CodeDir || s.Diff.Control != s.Forks[2] || len(s.Diff.Noise) != 0 || s.ControlChangedOutcome {
			t.Fatalf("control of deterministic code: %+v", s)
		}
	}
	bug := appCopy(t, "src/server.ts", refundBug, "")
	out, code := e.doppel("check", "--code", bug, "--scenario", "all", "--control=auto")
	var saved checkOut
	if err := json.Unmarshal(out, &saved); err != nil || code != 1 || len(saved.Forks) != 9 || saved.Scenarios[0].Control == nil || saved.Scenarios[1].Control != nil {
		t.Fatalf("auto runs a control only for the scenario that differs: exit %d: %s", code, out)
	}
	expected := filepath.Join(t.TempDir(), "expected.json")
	if err := os.WriteFile(expected, out, 0o644); err != nil {
		t.Fatal(err)
	}
	c = e.check(0, "--code", bug, "--scenario", "all", "--expect", expected)
	if !c.Changed || c.Expectations == nil || !c.Expectations.AsExpected || len(c.Expectations.Expected) != 3 {
		t.Fatalf("a saved check approves its own changes: %+v", c.Expectations)
	}
	for _, f := range c.Expectations.Expected {
		if f.Scenario != "default" || !strings.HasPrefix(f.Expectation, "saved:default:") {
			t.Fatalf("%+v", f)
		}
	}
	if s := c.Scenarios[0]; s.Expectations == nil || !s.Expectations.AsExpected || len(s.Expectations.Expected) != 3 || s.Diff.Expectations == nil {
		t.Fatalf("each scenario has its share: %+v", s)
	}
	c = e.check(1, "--code", appCopy(t, "", "", ""), "--scenario", "all", "--expect", expected)
	if c.Changed || c.Expectations.AsExpected || len(c.Expectations.Unmet) != 3 || len(c.Scenarios[0].Expectations.Unmet) != 3 || !c.Scenarios[1].Expectations.AsExpected {
		t.Fatalf("unmet approvals: %+v", c.Expectations)
	}
}

func TestCheckPinsBuildAcrossRebuild(t *testing.T) {
	t.Parallel()
	e := newEnv(t, backends[0])
	e.snapshot("base")
	branch := appCopy(t, "", "", "")
	gate := addBlocker(t, e, branch)
	e.check(0, "--code", branch, "--scenario", "default")
	type result struct {
		data []byte
		code int
	}
	done := make(chan result, 1)
	go func() {
		data, code := e.doppel("check", "--code", branch, "--scenario", "blocker", "--scenario", "default", "--parallel", "1")
		done <- result{data, code}
	}()
	waitStarted(t, gate)
	path := filepath.Join(e.app, "src", "files.ts")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, []byte("\n// changed while a check runs\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	var rebuilt snapshotOut
	e.ok(&rebuilt, "snapshot", "base", "--replace")
	if err := os.WriteFile(filepath.Join(gate, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r := <-done
	var c checkOut
	if err := json.Unmarshal(r.data, &c); err != nil || r.code != 0 {
		t.Fatalf("check across a rebuild: exit %d: %s", r.code, r.data)
	}
	second := c.Scenarios[1]
	if second.Name != "default" || second.Base.Stale != inputs.Stale || second.Branch.Stale != inputs.Stale {
		t.Fatalf("the second scenario must come from the check's build, now stale, not the new one: %+v %+v", second.Base, second.Branch)
	}
	if f := e.forks(); len(f) != 0 {
		t.Fatalf("forks left: %v", f)
	}
}

func addBlocker(t *testing.T, e *env, branch string) string {
	t.Helper()
	gate := t.TempDir()
	blocker := `import * as fs from "node:fs";
import * as path from "node:path";
import { performance } from "node:perf_hooks";
const gate = process.argv[2];
fs.writeFileSync(path.join(gate, "started-" + process.pid), "");
const deadline = performance.now() + 60000;
while (!fs.existsSync(path.join(gate, "go"))) {
  if (performance.now() > deadline) throw new Error("never told to go");
  await new Promise(resolve => setTimeout(resolve, 20));
}
await import("./scenario.ts");
`
	for _, dir := range []string{e.app, branch} {
		if err := os.WriteFile(filepath.Join(dir, "blocker.ts"), []byte(blocker), 0o644); err != nil {
			t.Fatal(err)
		}
		editCheckConfig(t, dir, e.b.config, func(c map[string]any) {
			c["scenarios"].(map[string]any)["blocker"] = map[string]any{
				"command": []string{"node", "--experimental-strip-types", "--experimental-sqlite", "--no-warnings", "blocker.ts", gate},
				"env":     map[string]string{"APP_URL": "${DOPPEL_APP_URL}"},
			}
		})
	}
	return gate
}

func waitStarted(t *testing.T, gate string) {
	t.Helper()
	for start := time.Now(); ; time.Sleep(50 * time.Millisecond) {
		if entries, _ := os.ReadDir(gate); len(entries) > 0 {
			return
		}
		if time.Since(start) > time.Minute {
			t.Fatal("the blocker scenario never started")
		}
	}
}

func TestInterruptedCheckForksNoMore(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("no SIGINT on Windows")
	}
	e := newEnv(t, backends[0])
	branch := appCopy(t, "", "", "")
	gate := addBlocker(t, e, branch)
	e.snapshot("base")
	cmd := exec.Command(bin, "check", "--code", branch, "--scenario", "blocker", "--scenario", "default", "--scenario", "double-booking",
		"--parallel", "1", "--json", "--config", filepath.Join(e.app, e.b.config), "--store", e.store)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitStarted(t, gate)
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	var got struct {
		Error struct{ Code, Message string }
		Check checkOut
	}
	if ex, ok := err.(*exec.ExitError); !ok || ex.ExitCode() != 2 || json.Unmarshal(stdout.Bytes(), &got) != nil || len(got.Check.Scenarios) != 3 {
		t.Fatalf("want exit 2 with every scenario: %v: %s", err, stdout.Bytes())
	}
	for i, s := range got.Check.Scenarios {
		if s.Error == nil || (i == 0) != (s.Kept && len(s.Forks) == 2) || (i > 0 && len(s.Forks) != 0) {
			t.Fatalf("scenario %s: %+v", s.Name, s)
		}
	}
	if f := e.forks(); len(f) != 2 {
		t.Fatalf("only the interrupted scenario keeps its forks: %v", f)
	}
}
