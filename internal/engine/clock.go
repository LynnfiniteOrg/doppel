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

func clockDrift(s *ScenarioCheckResult, step time.Duration) string {
	if step == 0 || !s.Changed || s.Base == nil || s.Branch == nil || !s.Base.OK || !s.Branch.OK {
		return ""
	}
	side, other, drift := "branch", "base", s.Branch.clockEnd.Sub(s.Base.clockEnd)
	if drift == 0 {
		return ""
	}
	if drift < 0 {
		side, other, drift = other, side, -drift
	}
	n := int64(drift / step)
	requests := "requests"
	if n == 1 {
		requests = "request"
	}
	return fmt.Sprintf("scenario %q: %s handled %d more %s than %s. The clock moves %s per request, so later times on that side can be up to %s ahead for no other reason. Rerun with \"clock_step\": \"0s\" to see the other differences alone.", s.Name, side, n, requests, other, step, drift)
}

func saveForkClock(fork *ForkMeta, clk *clock.Clock) error {
	if !clk.Steps() {
		return nil
	}
	return writeJSON(filepath.Join(fork.Path, forkClockFile), forkClock{Clock: clk.Now().Format(clock.Layout)})
}
