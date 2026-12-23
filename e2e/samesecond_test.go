package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sameSecondConfig = "doppel.samesecond.json"

func sameSecondApp(t *testing.T, bug string) string {
	return fixtureApp(t, "samesecond", "samesecond/server.mjs", `const bug = "";`, `const bug = "`+bug+`";`)
}

func sameSecondEnv(t *testing.T, dir string) *env {
	return &env{t: t, b: backend{"sqlite", sameSecondConfig}, app: dir, store: filepath.Join(t.TempDir(), "store")}
}

func TestCheckSeesBugsInsideOneSecond(t *testing.T) {
	t.Parallel()
	t.Run("unchanged code", func(t *testing.T) {
		e := sameSecondEnv(t, sameSecondApp(t, ""))
		c := e.check(0, "--code", sameSecondApp(t, ""), "--scenario", "tie", "--scenario", "cache", "--scenario", "limit", "--scenario", "strict")
		if len(c.Warnings) != 0 {
			t.Fatalf("unchanged code should match without warnings: %v", c.Warnings)
		}
		for _, s := range c.Scenarios {
			if s.StillClock == nil || !s.StillClock.Compared || s.StillClock.Runs != 1 {
				t.Errorf("%s: want one comparison with the clock standing still, got %+v", s.Name, s.StillClock)
			}
		}
	})

	for scenario, bug := range map[string]string{"tie": "tie", "cache": "cache", "limit": "limit", "burst": "limit"} {
		t.Run(scenario, func(t *testing.T) {
			e, branch := sameSecondEnv(t, sameSecondApp(t, "")), sameSecondApp(t, bug)
			c := e.check(1, "--code", branch, "--scenario", scenario)
			if scenario == "burst" {
				return
			}
			if len(c.Diff.Responses) == 0 || c.StillClock == nil || c.StillClock.Runs != 6 || c.StillClock.Differences != len(c.Diff.Responses) {
				t.Fatalf("want changed responses, confirmed by six runs: %+v %+v", c.Diff, c.StillClock)
			}
			for _, d := range c.Diff.Responses {
				if d["clock"] != "still" {
					t.Errorf("the report should say which clock found this: %v", d)
				}
			}
		})
	}

	t.Run("approval and reports", func(t *testing.T) {
		e, branch := sameSecondEnv(t, sameSecondApp(t, "")), sameSecondApp(t, "strict")
		approved := approve(t, e, "--code", branch, "--scenario", "strict")
		if c := e.check(0, "--code", branch, "--scenario", "strict", "--expect", approved); !c.Expectations.AsExpected {
			t.Fatalf("the saved check should approve the same difference: %+v", c.Expectations)
		}
		for _, format := range []string{"text", "markdown"} {
			got, _ := e.checkText("--code", branch, "--scenario", "strict", "--format", format)
			if !strings.Contains(got, "scenario exited 3 instead of 0 (only when requests share the same second)") {
				t.Errorf("%s does not say the scenario ends differently only in one second:\n%s", format, got)
			}
		}
	})

	t.Run("approving an exit code does not approve another", func(t *testing.T) {
		e := sameSecondEnv(t, sameSecondApp(t, ""))
		approved := approve(t, e, "--code", sameSecondApp(t, "exit3"), "--scenario", "exit")
		c := e.check(1, "--code", sameSecondApp(t, "exit3+exit4"), "--scenario", "exit", "--expect", approved)
		found := false
		for _, f := range c.Expectations.Unexpected {
			found = found || f.Section == "scenario" && f.Difference["clock"] == "still"
		}
		if !found {
			t.Fatalf("want the exit code seen only in one second: %+v %+v", c.Expectations, c.StillClock)
		}
	})

	t.Run("an exit code that a later run could not confirm", func(t *testing.T) {
		e := sameSecondEnv(t, sameSecondApp(t, ""))
		c := e.check(0, "--code", sameSecondApp(t, "exit4+stuck"), "--scenario", "exit")
		if c.Changed || len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "could not be confirmed, so it was not counted as a change") || c.StillClock.Compared || c.StillClock.Runs != 6 {
			t.Fatalf("a difference that is not counted must not change the verdict: changed %v, %v %+v", c.Changed, c.Warnings, c.StillClock)
		}
	})

	t.Run("approving a change does not approve a bug beside it", func(t *testing.T) {
		e, upper := sameSecondEnv(t, sameSecondApp(t, "")), sameSecondApp(t, "upper")
		approved := approve(t, e, "--code", upper, "--scenario", "cache")
		e.check(0, "--code", upper, "--scenario", "cache", "--expect", approved)
		buggy := sameSecondApp(t, "upper+cache")
		if c := e.check(1, "--code", buggy, "--scenario", "cache", "--expect", approved); len(c.Expectations.Unexpected) != 1 || c.StillClock.Differences != 1 {
			t.Fatalf("want only the wrong user from the cache: %+v %+v", c.Expectations, c.StillClock)
		}
		e.check(0, "--code", buggy, "--scenario", "cache", "--expect", approve(t, e, "--code", buggy, "--scenario", "cache"))
	})

	t.Run("unchanged code with an order of its own", func(t *testing.T) {
		e := sameSecondEnv(t, sameSecondApp(t, "shuffle"))
		c := e.check(0, "--code", sameSecondApp(t, "shuffle"), "--scenario", "list")
		if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "results varied between runs of the same code") || c.StillClock.Differences != 0 {
			t.Fatalf("where base differs from itself nothing can be confirmed: %v %+v", c.Warnings, c.StillClock)
		}
	})

	t.Run("unchanged code whose runs differ by chance", func(t *testing.T) {
		e := sameSecondEnv(t, sameSecondApp(t, "late"))
		c := e.check(0, "--code", sameSecondApp(t, "early"), "--scenario", "latest")
		if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "results varied between runs of the same code") || c.StillClock.Differences != 0 || c.StillClock.Runs != 6 {
			t.Fatalf("three runs a side can agree by chance, so more must look again: %v %+v", c.Warnings, c.StillClock)
		}
	})

	t.Run("a bug beside a value that varies", func(t *testing.T) {
		e := sameSecondEnv(t, sameSecondApp(t, "count"))
		c := e.check(1, "--code", sameSecondApp(t, "count+tie"), "--scenario", "latest")
		if c.StillClock.Differences != 1 {
			t.Fatalf("a value that varies must not hide a bug in the same reply: %+v %+v", c.Diff, c.StillClock)
		}
	})

	t.Run("a bug beside an order of its own", func(t *testing.T) {
		e := sameSecondEnv(t, sameSecondApp(t, "shuffle"))
		if c := e.check(1, "--code", sameSecondApp(t, "shuffle+limit"), "--scenario", "list", "--scenario", "limit"); c.Scenarios[0].Changed || !c.Scenarios[1].Changed {
			t.Fatalf("want only the limit reported: %+v", c.Scenarios)
		}
	})

	t.Run("a change that contains the time", func(t *testing.T) {
		e := sameSecondEnv(t, sameSecondApp(t, ""))
		c := e.check(1, "--code", sameSecondApp(t, "stamp"), "--scenario", "list")
		if c.StillClock.Differences != 0 || c.StillClock.Unclear == 0 || c.StillClock.Runs != 1 || len(c.Warnings) != 0 {
			t.Fatalf("the usual runs already report this change: %+v %v", c.StillClock, c.Warnings)
		}
	})

	for name, bugs := range map[string][2]string{"branch": {"", "once"}, "base": {"once", ""}} {
		t.Run("a difference in one "+name+" run only", func(t *testing.T) {
			for _, control := range []string{"off", "auto"} {
				e := sameSecondEnv(t, sameSecondApp(t, bugs[0]))
				c := e.check(0, "--code", sameSecondApp(t, bugs[1]), "--scenario", "tie", "--control="+control)
				if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "results varied between runs of the same code") || c.StillClock.Unconfirmed != 1 {
					t.Fatalf("control %s: want a warning instead of a change: %v %+v", control, c.Warnings, c.StillClock)
				}
			}
		})
	}
}

func TestCheckSaysWhenOneSecondIsNotTested(t *testing.T) {
	t.Parallel()
	for scenario, reason := range map[string]string{"expiry": "exit 4", "poll": "was stopped"} {
		t.Run("needs time to move: "+scenario, func(t *testing.T) {
			e, branch := sameSecondEnv(t, sameSecondApp(t, "")), sameSecondApp(t, "tie")
			c := e.check(0, "--code", branch, "--scenario", scenario)
			if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "were not tested") || !strings.Contains(c.Warnings[0], reason) || c.StillClock.Compared {
				t.Fatalf("the check must say same-second bugs were not tested (%s): %v %+v", reason, c.Warnings, c.StillClock)
			}
			if scenario == "expiry" {
				if got, _ := e.checkText("--code", branch, "--scenario", scenario); !strings.Contains(got, "same behavior, but same-second bugs were NOT tested") {
					t.Fatalf("the first line must not read as a clean pass:\n%s", got)
				}
			}
		})
	}

	for name, limit := range map[string]struct {
		args  []string
		setup bool
	}{"a run limit": {args: []string{"--max-concurrent-runs", "1"}}, "run.setup": {setup: true}} {
		t.Run("needs time to move, with "+name, func(t *testing.T) {
			dirs := []string{sameSecondApp(t, ""), sameSecondApp(t, "")}
			for _, dir := range dirs {
				editCheckConfig(t, dir, sameSecondConfig, func(c map[string]any) {
					if limit.setup {
						c["run"] = map[string]any{"setup": [][]string{{"node", "-e", "0"}}}
					}
				})
			}
			c := sameSecondEnv(t, dirs[0]).check(0, append([]string{"--code", dirs[1], "--scenario", "poll"}, limit.args...)...)
			if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "was stopped") || c.StillClock.Compared {
				t.Fatalf("want the hanging runs stopped: %v %+v", c.Warnings, c.StillClock)
			}
		})
	}

	t.Run("the scenario's own timeout", func(t *testing.T) {
		dirs := []string{sameSecondApp(t, ""), sameSecondApp(t, "wait")}
		for _, dir := range dirs {
			editCheckConfig(t, dir, sameSecondConfig, func(c map[string]any) {
				c["scenarios"].(map[string]any)["tie"].(map[string]any)["timeout"] = "5s"
			})
		}
		c := sameSecondEnv(t, dirs[0]).check(0, "--code", dirs[1], "--scenario", "tie")
		if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "were not tested") || !strings.Contains(c.Warnings[0], "(branch: ") || c.StillClock.Compared {
			t.Fatalf("a scenario that times out only then keeps the verdict: %v %+v", c.Warnings, c.StillClock)
		}
	})

	t.Run("clock_step set", func(t *testing.T) {
		stepped := func(bug string) string {
			dir := sameSecondApp(t, bug)
			path := filepath.Join(dir, sameSecondConfig)
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(strings.Replace(string(b), "{", `{ "clock_step": "1s",`, 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			return dir
		}
		if c := sameSecondEnv(t, stepped("")).check(0, "--code", stepped("tie"), "--scenario", "tie"); c.StillClock == nil || c.StillClock.Compared || c.StillClock.Reason != "clock_step is set" || len(c.Forks) != 2 || len(c.Warnings) != 0 {
			t.Fatalf("a clock_step in doppel.json must be the only clock, and the check must say so: %+v %v", c.StillClock, c.Forks)
		}
		if got, code := sameSecondEnv(t, stepped("")).checkText("--code", stepped(""), "--scenario", "tie"); code != 0 || !strings.Contains(got, "same-second check: not run, because doppel.json sets clock_step") {
			t.Fatalf("exit %d: %s", code, got)
		}
	})
}

func approve(t *testing.T, e *env, args ...string) string {
	t.Helper()
	saved, code := e.doppel(append([]string{"check"}, args...)...)
	path := filepath.Join(t.TempDir(), "approved.json")
	if code != 1 {
		t.Fatalf("exit %d: %s", code, saved)
	}
	if err := os.WriteFile(path, saved, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCheckKeepsForksOnlyForAnErrorWithExpect(t *testing.T) {
	t.Parallel()
	e := sameSecondEnv(t, sameSecondApp(t, ""))
	approved := approve(t, e, "--code", sameSecondApp(t, "changed"), "--scenario", "tie")
	c := e.check(1, "--code", sameSecondApp(t, "boot"), "--scenario", "tie", "--expect", approved)
	if left := e.forks(); c.Kept || len(left) != 0 {
		t.Fatalf("an unmet rule is a verdict, so no forks stay: kept %v, %v", c.Kept, left)
	}
	if out, code := e.doppel("check", "--code", sameSecondApp(t, "boot+changed"), "--scenario", "tie", "--expect", approved); code != 2 || len(e.forks()) != 4 {
		t.Fatalf("a failed still run beside an approved change is an error, so its forks stay: exit %d, %v: %s", code, e.forks(), out)
	}
}

func TestCheckKeepsItsVerdictWhenAStillRunFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		bug, warning, failure string
		exit                  int
	}{
		{bug: "wait", exit: 0, warning: "(branch: it was stopped because a run had not finished after"},
		{bug: "wait+changed", exit: 1, warning: "(branch: it was stopped because a run had not finished after"},
		{bug: "boot", exit: 2, failure: "the branch run with the clock standing still failed"},
		{bug: "boot+changed", exit: 1, warning: "not tested, because the branch run with the clock standing still failed"},
		{bug: "reboot", exit: 2, failure: "while confirming a difference seen with the clock standing still"},
		{bug: "reboot+changed", exit: 1, warning: "while confirming a difference seen with the clock standing still"},
	} {
		t.Run(tc.bug, func(t *testing.T) {
			e := sameSecondEnv(t, sameSecondApp(t, ""))
			out, code := e.doppel("check", "--code", sameSecondApp(t, tc.bug), "--scenario", "tie")
			if code != tc.exit {
				t.Fatalf("exit %d, want %d: %s", code, tc.exit, out)
			}
			var c checkOut
			if code == 2 {
				var failed failedCheckOut
				if err := json.Unmarshal(out, &failed); err != nil || !strings.Contains(failed.Error.Message, tc.failure) {
					t.Fatalf("want %q in the error: %s", tc.failure, out)
				}
				return
			}
			if err := json.Unmarshal(out, &c); err != nil {
				t.Fatal(err)
			}
			if c.Changed != (tc.exit == 1) || (len(c.Diff.Responses) > 0) != c.Changed || !strings.Contains(strings.Join(c.Warnings, "\n"), tc.warning) {
				t.Fatalf("want the normal runs' verdict and %q: %v %+v", tc.warning, c.Warnings, c.Diff)
			}
			if left := e.forks(); c.Kept || len(left) != 0 {
				t.Fatalf("a check with a verdict leaves no forks: kept %v, %v", c.Kept, left)
			}
			if tc.warning != "" && (c.StillClock == nil || c.StillClock.Compared || c.StillClock.Reason == "") {
				t.Fatalf("the JSON must say same-second bugs were not tested: %+v", c.StillClock)
			}
		})
	}
}
