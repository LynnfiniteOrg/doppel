package engine

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/envvars"
	"github.com/LynnfiniteOrg/doppel/internal/ownfile"
	"github.com/LynnfiniteOrg/doppel/internal/proc"
	replay "github.com/LynnfiniteOrg/doppel/internal/scenario"
)

func (p *Project) runScenario(ctx context.Context, c *config.Config, s config.Scenario, role string, vars map[string]string, res *RunResult) error {
	path := filepath.Join(res.Dir, "scenario.log")
	log, err := ownfile.Create(path)
	if err != nil {
		return err
	}
	defer log.Close()
	if s.Replay != "" {
		file := s.Replay
		if !filepath.IsAbs(file) {
			file = filepath.Join(c.Dir, file)
		}
		f, err := replay.Load(file)
		if err != nil {
			return errorf(ErrScenarioInvalid, "load replay scenario: %v", err)
		}
		runCtx, cancel := context.WithTimeout(ctx, s.Timeout.Duration)
		defer cancel()
		err = f.Replay(runCtx, vars[envvars.AppURL], log)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if runCtx.Err() != nil {
			return errorf(ErrScenarioTimeout, "the scenario ran longer than %s", s.Timeout.Duration)
		}
		if err != nil {
			res.ExitCode = 1
			fmt.Fprintln(log, err)
		}
	} else {
		argv, env, err := p.command(c, s.Command, role, vars, s.Env)
		if err != nil {
			return err
		}
		if err := context.Cause(ctx); err != nil {
			return err
		}
		sp, err := proc.Start(argv, c.Dir, env, log, kernel(env))
		if err != nil {
			return fmt.Errorf("start scenario: %w", err)
		}
		select {
		case <-sp.Done():
		case <-time.After(s.Timeout.Duration):
			sp.Stop(5 * time.Second)
			return errorf(ErrScenarioTimeout, "the scenario ran longer than %s", s.Timeout.Duration)
		case <-ctx.Done():
			sp.Stop(5 * time.Second)
			return ctx.Err()
		}
		sp.Stop(5 * time.Second)
		res.ExitCode, err = sp.Wait()
		if err != nil {
			return err
		}
	}
	res.ExpectedExitCode, res.replayed = s.ExitCode, s.Replay != ""
	res.OK = res.ExitCode == s.ExitCode
	res.Output = tail(path, 20)
	return nil
}
