package e2e

import (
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
			if scenario == "burst" && len(c.Diff.Responses) > 0 {
				return
			}
			if len(c.Diff.Responses) == 0 || c.StillClock == nil || c.StillClock.Runs != 3 || c.StillClock.Differences != len(c.Diff.Responses) {
				t.Fatalf("want changed responses, confirmed by three runs: %+v %+v", c.Diff, c.StillClock)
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
		saved, code := e.doppel("check", "--code", branch, "--scenario", "strict")
		if code != 1 {
			t.Fatalf("exit %d: %s", code, saved)
		}
		approved := filepath.Join(t.TempDir(), "approved.json")
		if err := os.WriteFile(approved, saved, 0o644); err != nil {
			t.Fatal(err)
		}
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

	t.Run("a difference in one run only", func(t *testing.T) {
		e := sameSecondEnv(t, sameSecondApp(t, ""))
		c := e.check(0, "--code", sameSecondApp(t, "once"), "--scenario", "tie")
		if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "results varied between runs of the same code") || c.StillClock.Unconfirmed != 1 {
			t.Fatalf("want a warning instead of a change: %v %+v", c.Warnings, c.StillClock)
		}
	})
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
		if c := sameSecondEnv(t, stepped("")).check(0, "--code", stepped("tie"), "--scenario", "tie"); c.StillClock != nil || len(c.Forks) != 2 {
			t.Fatalf("a clock_step in doppel.json must be the only clock: %+v %v", c.StillClock, c.Forks)
		}
	})
}
