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

func newClock(c *config.Config, base time.Time, dir string) (*clock.Clock, error) {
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
		return t, nil
	}
	return c.ClockTime(), nil
}

func clockDrift(s *ScenarioCheckResult) string {
	if !s.Changed || s.Base == nil || s.Branch == nil || !s.Base.OK || !s.Branch.OK {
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
	requests := "requests"
	if n == 1 {
		requests = "request"
	}
	step := s.Base.step
	return fmt.Sprintf("scenario %q: %s handled %d more %s than %s. The clock moves %s per request, so later times on that side can be up to %s ahead for no other reason. To see the other differences alone, rerun with \"clock_step\": \"0s\" in both doppel.json files, then remove it: a fixed clock can hide changes.", s.Name, side, n, requests, other, step, time.Duration(n)*step)
}

func saveForkClock(fork *ForkMeta, clk *clock.Clock) error {
	if !clk.Steps() {
		return nil
	}
	return writeJSON(filepath.Join(fork.Path, forkClockFile), forkClock{Clock: clk.Now().Format(clock.Layout)})
}
