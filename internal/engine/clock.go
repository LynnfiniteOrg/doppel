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

func saveForkClock(fork *ForkMeta, clk *clock.Clock) error {
	if !clk.Steps() {
		return nil
	}
	return writeJSON(filepath.Join(fork.Path, forkClockFile), forkClock{Clock: clk.Now().Format(clock.Layout)})
}
