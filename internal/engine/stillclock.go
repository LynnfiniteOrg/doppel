package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/diff"
)

const (
	stillPairsToAgree  = 3
	stillPairsToReport = 6
	stillRunMinimum    = 10 * time.Second
)

type StillClock struct {
	Compared       bool       `json:"compared"`
	Base           *RunResult `json:"base"`
	Branch         *RunResult `json:"branch"`
	Reason         string     `json:"reason,omitempty"`
	Runs           int        `json:"runs"`
	Differences    int        `json:"differences"`
	OutcomeChanged bool       `json:"outcome_changed,omitempty"`
	Unconfirmed    int        `json:"unconfirmed,omitempty"`
	Unclear        int        `json:"unclear,omitempty"`
}

type stillSide struct {
	name string
	fork *ForkMeta
	run  *RunResult
	dump preparedFork
	err  error

	stopped bool
	forkMS  int64
}

type stillPair struct{ base, branch stillSide }

type stillRuns struct {
	p       *Project
	parent  context.Context
	ctx     context.Context
	cancel  context.CancelFunc
	cr      *checkRun
	request string
	names   checkFork
	hooks   *diskHooks
	wg      sync.WaitGroup
	mu      sync.Mutex
	running map[string]time.Time
	limit   time.Duration
	cut     bool
	settled bool

	waited                int
	forkMS, runMS, diffMS int64
	pairs                 []*stillPair

	clock             time.Time
	compared          int
	found, baseVaries []*diff.Report
}

func OutcomeDifferences(base, branch *RunResult, still *StillClock) (outcome, stillOutcome *diff.Finding) {
	if base != nil && branch != nil {
		outcome = diff.ScenarioDifference(base.OK, base.ExitCode, branch.OK, branch.ExitCode)
	}
	if still != nil && still.OutcomeChanged {
		stillOutcome = diff.StillClockDifference(still.Base.OK, still.Base.ExitCode, still.Branch.OK, still.Branch.ExitCode)
	}
	return outcome, stillOutcome
}

const ClockStepSet = "clock_step is set"

func stillClockApplies(base, branch *config.Config) (run, skipped bool) {
	steps := base.ClockStep.Duration > 0 || branch.ClockStep.Duration > 0
	set := base.ClockStepSet || branch.ClockStepSet
	return steps && !set, steps && set
}

func (p *Project) newStillRuns(parent context.Context, cr *checkRun, request string, names checkFork, hooks *diskHooks) *stillRuns {
	ctx, cancel := context.WithCancel(parent)
	r := &stillRuns{p: p, parent: parent, ctx: ctx, cancel: cancel, cr: cr, request: request, names: names, running: map[string]time.Time{}}
	r.hooks = r.track(hooks)
	return r
}

func (r *stillRuns) start(pairs int) {
	for range pairs {
		n := len(r.pairs) + 1
		suffix := "-still"
		if n > 1 {
			suffix += fmt.Sprint(n)
		}
		pair := &stillPair{stillSide{name: r.names.base + suffix}, stillSide{name: r.names.branch + suffix}}
		r.pairs = append(r.pairs, pair)
		execute := func(s *stillSide, code string, co *checkout) func() {
			return func() {
				defer func() { s.stopped = s.err != nil && (r.ctx.Err() != nil || hasCode(s.err, ErrScenarioTimeout)) }()
				s.dump.keep = r.cr.o.Keep
				began := time.Now()
				s.fork, s.err = r.p.forkBuildOf(r.ctx, r.cr.snap, s.name)
				if s.forkMS = time.Since(began).Milliseconds(); s.err != nil {
					return
				}
				s.run, s.err = r.p.runCoordinatedCached(r.ctx, s.name, RunOptions{Scenario: r.request, Code: code, MaxConcurrentRuns: r.cr.o.MaxConcurrentRuns, holdClock: true}, co, &s.dump, r.hooks, r.cr.snapCache)
			}
		}
		r.wg.Go(func() {
			runScenarioExecutions(r.cr.same, r.cr.baseCheckout.setup, false, execute(&pair.base, r.cr.o.Base, r.cr.baseCheckout), execute(&pair.branch, r.cr.o.Code, r.cr.branchCheckout), nil, &pair.base.err, &pair.branch.err)
		})
	}
}

func (r *stillRuns) each(visit func(*stillSide)) {
	for _, pair := range r.pairs {
		visit(&pair.base)
		visit(&pair.branch)
	}
}

func (r *stillRuns) wait() {
	began := time.Now()
	defer func() {
		waited := time.Since(began).Milliseconds()
		var forked int64
		for _, pair := range r.pairs[r.waited:] {
			forked = max(forked, pair.base.forkMS, pair.branch.forkMS)
		}
		r.waited, forked = len(r.pairs), min(forked, waited)
		r.forkMS += forked
		r.runMS += waited - forked
	}()
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	for {
		timer := time.NewTimer(r.untilCut())
		select {
		case <-done:
			timer.Stop()
			return
		case <-timer.C:
			if r.untilCut() == 0 {
				r.cut = true
				r.cancel()
				<-done
				return
			}
		}
	}
}

func (r *stillRuns) untilCut() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	left := r.limit
	for _, began := range r.running {
		left = min(left, max(0, r.limit-time.Since(began)))
	}
	return left
}

func (r *stillRuns) track(hooks *diskHooks) *diskHooks {
	return &diskHooks{
		enterRun: hooks.enterRun,
		onTurn: func(fork string, begins bool) {
			r.mu.Lock()
			defer r.mu.Unlock()
			if begins {
				r.running[fork] = time.Now()
			} else {
				delete(r.running, fork)
			}
		},
		leaveRun: func(fork string) {
			r.mu.Lock()
			delete(r.running, fork)
			r.mu.Unlock()
			hooks.leaveRun(fork)
		},
		sample: hooks.sample,
	}
}

func (r *stillRuns) reason(side *stillSide) string {
	if side.stopped && !hasCode(side.err, ErrScenarioTimeout) {
		return fmt.Sprintf("it was stopped because a run had not finished after %s", r.limit.Round(time.Second))
	}
	return checkError(side.err).Message
}

func (r *stillRuns) unfinished() (stopped string, crash error) {
	for _, pair := range r.pairs {
		for _, side := range []struct {
			name string
			run  *stillSide
		}{{"base", &pair.base}, {"branch", &pair.branch}} {
			switch {
			case side.run.err == nil:
			case side.run.stopped:
				if stopped == "" {
					stopped = side.name + ": " + r.reason(side.run)
				}
			case crash == nil:
				crash = &Error{Code: checkError(side.run.err).Code, Message: fmt.Sprintf("the %s run with the clock standing still failed: %s", side.name, r.reason(side.run))}
			}
		}
	}
	return stopped, crash
}

func (c *StillClock) notTested(reason string) {
	c.Compared, c.Reason, c.OutcomeChanged = false, reason, false
}

func (r *stillRuns) compare(base, branch *stillSide, control *stillSide) (*diff.Report, error) {
	defer func(began time.Time) { r.diffMS += time.Since(began).Milliseconds() }(time.Now())
	dumps, learnFrom := map[string]preparedFork{base.name: base.dump, branch.name: branch.dump}, ""
	if control != nil {
		dumps[control.name], learnFrom = control.dump, control.name
	}
	report, _, _, err := r.p.compareCheck(r.ctx, base.name, branch.name, learnFrom, r.cr.snapCache, dumps, r.cr.cache, false, false)
	if err != nil {
		return nil, err
	}
	return report.At(r.clock), nil
}

func (r *stillRuns) newOutcome(s *ScenarioCheckResult) bool {
	steady := func(pair *stillPair) bool { return sameOutcome(pair.base.run, r.pairs[0].base.run) }
	return !slices.ContainsFunc(r.pairs, func(pair *stillPair) bool { return !steady(pair) }) && !slices.ContainsFunc(r.pairs, func(a *stillPair) bool {
		return slices.ContainsFunc(r.pairs, func(b *stillPair) bool {
			known := sameOutcome(a.base.run, s.Base) && sameOutcome(b.branch.run, s.Branch)
			return known || sameOutcome(a.base.run, b.branch.run)
		})
	})
}

func (r *stillRuns) compareNewPairs(known []*diff.Report) error {
	fresh := func(i int) bool { return i >= r.compared }
	for i, a := range r.pairs {
		other := r.pairs[max(i-1, 1-i)]
		if i > 0 && fresh(i) {
			c, err := r.compare(&other.base, &a.base, nil)
			if err != nil {
				return err
			}
			r.baseVaries = append(r.baseVaries, c)
		}
		var control *stillSide
		if r.cr.o.Control != ControlOff {
			control = &other.base
		}
		for j, b := range r.pairs {
			if !fresh(i) && !fresh(j) {
				continue
			}
			c, err := r.compare(&a.base, &b.branch, control)
			if err != nil {
				return err
			}
			again, _ := c.Against(known...)
			r.found = append(r.found, again)
		}
	}
	r.compared = len(r.pairs)
	return nil
}

func (r *stillRuns) settle(s *ScenarioCheckResult, known []*diff.Report, uncontrolled func() (*diff.Report, error)) (found *diff.Report, warnings []string, err error) {
	r.settled = true
	if len(r.pairs) == 0 {
		r.start(1)
	}
	r.wait()
	if err := r.parent.Err(); err != nil {
		return nil, nil, err
	}
	first := r.pairs[0]
	if first.base.err != nil && first.branch.err != nil {
		s.StillClock = &StillClock{Runs: 1}
		s.StillClock.notTested("neither run finished")
		return nil, []string{fmt.Sprintf("scenario %q: bugs that need two requests in the same second were not tested, because neither checkout got through the scenario with the clock standing still (base: %s; branch: %s).", s.Name, r.reason(&first.base), r.reason(&first.branch))}, nil
	}
	s.StillClock = &StillClock{Base: first.base.run, Branch: first.branch.run, Runs: 1}
	stopped, crash := r.unfinished()
	if crash != nil {
		s.StillClock.notTested("a run failed")
		return nil, nil, crash
	}
	if stopped != "" {
		s.StillClock.notTested("a run did not finish")
		return nil, []string{fmt.Sprintf("scenario %q: bugs that need two requests in the same second were not tested, because one checkout did not get through the scenario with the clock standing still (%s).", s.Name, stopped)}, nil
	}
	if !first.base.run.OK && !first.branch.run.OK {
		s.StillClock.notTested("the scenario failed in both checkouts")
		return nil, []string{fmt.Sprintf("scenario %q: bugs that need two requests in the same second were not tested, because with the clock standing still the scenario fails in both checkouts (base: %s, branch: %s).", s.Name, outcomeText(first.base.run), outcomeText(first.branch.run))}, nil
	}
	s.StillClock.Compared = true
	r.clock = r.p.Config.ClockTime()
	for _, k := range known {
		k.At(r.clock)
	}
	report, err := r.compare(&first.base, &first.branch, nil)
	if err != nil {
		return nil, nil, err
	}
	outcome := r.newOutcome(s)
	fresh, unclear := report.Against(known...)
	if !fresh.Equal && uncontrolled != nil {
		moving, err := uncontrolled()
		if err != nil {
			return nil, nil, err
		}
		known = append(known, moving.At(r.clock))
		fresh, unclear = report.Against(known...)
	}
	s.StillClock.Unclear = len(unclear.Findings())
	if fresh.Equal && !outcome {
		return nil, nil, nil
	}
	for _, pairs := range []int{stillPairsToAgree, stillPairsToReport} {
		r.start(pairs - len(r.pairs))
		r.wait()
		s.StillClock.Runs = len(r.pairs)
		if err := r.parent.Err(); err != nil {
			return nil, nil, err
		}
		if stopped, crash = r.unfinished(); stopped != "" || crash != nil {
			seen := topTexts(fresh, outcome)
			s.StillClock.notTested("a difference could not be confirmed")
			if crash != nil {
				return nil, nil, &Error{Code: checkError(crash).Code, Message: fmt.Sprintf("%s (while confirming a difference seen with the clock standing still: %s)", crash.Error(), seen)}
			}
			return nil, []string{fmt.Sprintf("scenario %q: a difference seen with the clock standing still could not be confirmed, so it was not counted as a change: %s. A run that repeats it did not finish (%s).", s.Name, seen, stopped)}, nil
		}
		if err := r.compareNewPairs(known); err != nil {
			return nil, nil, err
		}
		found = diff.Confirmed(r.found, r.baseVaries, known)
		s.StillClock.OutcomeChanged = outcome && r.newOutcome(s)
		if found.Equal && !s.StillClock.OutcomeChanged {
			break
		}
	}
	s.StillClock.Differences = len(found.Findings())
	unsettled, unclear := fresh.Unsettled(found, r.baseVaries, known)
	s.StillClock.Unclear += len(unclear.Findings())
	s.StillClock.Unconfirmed = len(unsettled.Findings())
	outcomeVaried := outcome && !s.StillClock.OutcomeChanged
	varied := topTexts(unsettled, outcomeVaried)
	if outcomeVaried {
		s.StillClock.Unconfirmed++
	}
	if varied != "" {
		warnings = append(warnings, fmt.Sprintf("scenario %q: with the clock standing still, results varied between runs of the same code, so this was not counted as a change: %s. Requests that overlap can cause this, and so can a bug that shows only some of the time.", s.Name, varied))
	}
	return found, warnings, nil
}

func topTexts(r *diff.Report, outcome bool) string {
	var texts []string
	if !r.Equal {
		for _, item := range r.Summary.Top {
			texts = append(texts, item.Text)
		}
	}
	if outcome {
		texts = append(texts, "how the scenario ended")
	}
	return strings.Join(texts, "; ")
}

func (r *stillRuns) stop(s *ScenarioCheckResult, out *scenarioOutcome, disks *diskTracker) {
	r.cancel()
	r.wg.Wait()
	r.each(func(side *stillSide) {
		if side.fork == nil {
			return
		}
		out.recordFork(side.fork, disks)
		out.stillRuns = append(out.stillRuns, side.run)
		if side.run != nil && side.run.Cost != nil {
			out.forkBytes[side.name] = side.run.Cost.DiskAfterBytes
			disks.set(side.name, side.run.Cost.DiskAfterBytes)
		}
		if r.settled || r.p.dropFork(side.name) != nil {
			s.Forks = append(s.Forks, side.name)
		} else {
			disks.drop(side.name)
		}
	})
}

func (p *Project) addStillClock(still *stillRuns, s *ScenarioCheckResult, out *scenarioOutcome, runMS, diffMS *int64, uncontrolled func() (*diff.Report, error), known ...*diff.Report) error {
	still.limit = stillRunMinimum
	for _, run := range []*RunResult{s.Base, s.Branch} {
		still.limit = max(still.limit, 3*(time.Duration(run.DurationMS)*time.Millisecond-run.turnWait))
	}
	found, warnings, err := still.settle(s, known, uncontrolled)
	out.forkMS += still.forkMS
	*runMS += still.runMS
	*diffMS += still.diffMS
	if err != nil {
		if still.parent.Err() != nil {
			return err
		}
		out.stillErr = err
		return nil
	}
	out.warnings = append(out.warnings, warnings...)
	s.Diff.Warnings = append(s.Diff.Warnings, warnings...)
	if found != nil && !found.Equal {
		s.Diff.Add(found, diff.StillClock)
		s.Changed = true
	}
	if s.StillClock.OutcomeChanged {
		_, out.stillScenario = OutcomeDifferences(s.Base, s.Branch, s.StillClock)
		s.Changed = true
	}
	if s.Changed {
		s.ControlChangedOutcome = false
	}
	return nil
}
