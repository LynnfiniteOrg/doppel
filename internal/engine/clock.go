package engine

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/clock"
	"github.com/LynnfiniteOrg/doppel/internal/config"
)

const forkClockFile = "clock.json"

type forkClock struct {
	Clock string `json:"clock"`
}

func newClock(c *config.Config, base time.Time, hold bool, dir string) (*clock.Clock, error) {
	if hold {
		return clock.Held(base.Add(c.ClockStep.Duration)), nil
	}
	if c.ClockStep.Duration == 0 {
		return clock.Fixed(c.ClockTime()), nil
	}
	return clock.Stepped(base, c.ClockStep.Duration, filepath.Join(dir, clock.FileName))
}

func withClock(vars map[string]string, clk *clock.Clock) map[string]string {
	env := clk.Env()
	if env == nil {
		return vars
	}
	out := maps.Clone(vars)
	maps.Copy(out, env)
	return out
}

func withSetupClock(vars map[string]string, clk *clock.Clock) map[string]string {
	out := withClock(vars, clk)
	if clk.Steps() {
		out["DOPPEL_INTERNAL_SETUP_CLOCK_FILE"] = out[clock.FileVar]
	}
	return out
}

func runClockBase(c *config.Config, snap SnapshotMeta, fork *ForkMeta) (time.Time, error) {
	var fc forkClock
	err := readJSON(filepath.Join(fork.Path, forkClockFile), &fc)
	switch {
	case err == nil:
		t, err := time.Parse(time.RFC3339, fc.Clock)
		if err != nil {
			return time.Time{}, fmt.Errorf("%s: %w", forkClockFile, err)
		}
		return t, nil
	case !errors.Is(err, os.ErrNotExist):
		return time.Time{}, err
	}
	if snap.ClockEnd != "" {
		t, err := time.Parse(time.RFC3339, snap.ClockEnd)
		if err != nil {
			return time.Time{}, fmt.Errorf("snapshot clock_end: %w", err)
		}
		start, err := time.Parse(time.RFC3339, snap.Clock)
		if err != nil {
			return time.Time{}, fmt.Errorf("snapshot clock: %w", err)
		}
		return c.ClockTime().Add(t.Sub(start)), nil
	}
	return c.ClockTime(), nil
}

func clockDrift(s *ScenarioCheckResult) string {
	if !s.Changed || s.Base == nil || s.Branch == nil || !s.Base.OK || !s.Branch.OK {
		return ""
	}
	if s.Expectations != nil && s.Expectations.AsExpected {
		return ""
	}
	if s.Base.step != s.Branch.step {
		return fmt.Sprintf("scenario %q: clock_step is %s in base and %s in branch, so times differ for that reason alone. Use the same value in both doppel.json files.", s.Name, s.Base.step, s.Branch.step)
	}
	side, other, n := "branch", "base", s.Branch.ticks-s.Base.ticks
	if n < 0 {
		side, other, n = other, side, -n
	}
	if n == 0 {
		return ""
	}
	times := "times"
	if n == 1 {
		times = "time"
	}
	step := s.Base.step
	return fmt.Sprintf("scenario %q: requests moved the clock %d more %s in %s than in %s, so it ended %s ahead there. Times saved along the way can differ by more or less than that for no other reason. Check the differences that are not times first. See \"When request counts differ\" in docs/config.md.", s.Name, n, times, side, other, time.Duration(n)*step)
}

func saveForkClock(fork *ForkMeta, clk *clock.Clock) error {
	if !clk.Steps() {
		return nil
	}
	return writeJSON(filepath.Join(fork.Path, forkClockFile), forkClock{Clock: clk.Now().Format(clock.Layout)})
}
