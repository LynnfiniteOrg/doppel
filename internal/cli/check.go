package cli

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
)

type checkView struct {
	base, branch, control *engine.RunResult
	controlMode           string
	controlChangedOutcome bool
	diff                  *diff.Report
	summary               *diff.Summary
	coverage              *engine.Coverage
	still                 *engine.StillClock

	failed bool
}

func (v checkView) controlUnused() bool {
	return v.base != nil && v.control != nil && (v.base.OK != v.control.OK || v.base.ExitCode != v.control.ExitCode)
}

func (v checkView) endedDifferently() bool {
	return v.base != nil && v.branch != nil && (v.base.OK != v.branch.OK || v.base.ExitCode != v.branch.ExitCode)
}

func withoutShown(d *diff.Report, shown []string) *diff.Report {
	out := *d
	out.Warnings = slices.DeleteFunc(slices.Clone(d.Warnings), func(w string) bool { return slices.Contains(shown, w) })
	return &out
}

func (v checkView) showDiff() bool { return v.diff != nil && !(v.failed && v.diff.Equal) }

func singleView(r *engine.CheckResult) checkView {
	return checkView{r.Base, r.Branch, r.Control, r.ControlMode, r.ControlChangedOutcome, r.Diff, checkEffectiveSummary(r), r.Coverage, r.StillClock, checkIncomplete(r)}
}

func checkIncomplete(r *engine.CheckResult) bool {
	return slices.ContainsFunc(r.Scenarios, func(s engine.ScenarioCheckResult) bool { return s.Error != nil })
}

func scenarioView(r *engine.CheckResult, s engine.ScenarioCheckResult) checkView {
	return checkView{s.Base, s.Branch, s.Control, r.ControlMode, s.ControlChangedOutcome, s.Diff, scenarioEffectiveSummary(s), s.Coverage, s.StillClock, s.Error != nil}
}

func checkEffectiveSummary(r *engine.CheckResult) *diff.Summary {
	if r == nil {
		return nil
	}
	if r.Summary != nil {
		return r.Summary
	}
	if len(r.Scenarios) > 0 {
		inputs := make([]diff.ScenarioSummaryInput, len(r.Scenarios))
		for i, s := range r.Scenarios {
			inputs[i] = scenarioSummaryInput(s)
		}
		return diff.SummarizeCheck(inputs)
	}
	outcome, still := engine.OutcomeDifferences(r.Base, r.Branch, r.StillClock)
	return diff.SummarizeScenario("", r.Diff, outcome, "", still)
}

func scenarioEffectiveSummary(s engine.ScenarioCheckResult) *diff.Summary {
	if s.Summary != nil {
		return s.Summary
	}
	in := scenarioSummaryInput(s)
	return diff.SummarizeScenario(in.Name, in.Report, in.Outcome, in.ErrorCode, in.StillOutcome)
}

func scenarioSummaryInput(s engine.ScenarioCheckResult) diff.ScenarioSummaryInput {
	outcome, still := engine.OutcomeDifferences(s.Base, s.Branch, s.StillClock)
	errCode := ""
	if s.Error != nil {
		errCode = string(s.Error.Code)
	}
	return diff.ScenarioSummaryInput{Name: s.Name, Report: s.Diff, Outcome: outcome, StillOutcome: still, ErrorCode: errCode}
}

func checkExit(r *engine.CheckResult) int {
	if (r.Expectations != nil && !r.Expectations.AsExpected) || (r.Expectations == nil && r.Changed) {
		return ExitNegative
	}
	return ExitOK
}

func keptForks(r *engine.CheckResult) []string {
	if len(r.Scenarios) <= 1 {
		if r.Kept {
			return r.Forks
		}
		return nil
	}
	var kept []string
	for _, s := range r.Scenarios {
		if s.Kept {
			kept = append(kept, s.Forks...)
		}
	}
	return kept
}

func renderCheck(w io.Writer, r *engine.CheckResult) {
	if len(r.Scenarios) > 1 {
		renderChecks(w, r)
		return
	}
	verdict := "same behavior" + stillClockCaveat(r.Scenarios)
	if r.Changed {
		verdict = "CHANGED behavior"
	}
	if r.Expectations != nil {
		verdict = "behavior as expected" + stillClockCaveat(r.Scenarios)
		if !r.Expectations.AsExpected {
			verdict = "UNEXPECTED behavior"
		}
	}
	if checkIncomplete(r) {
		verdict = "FAILED, not a reliable comparison"
	}
	fmt.Fprintf(w, "check: %s (%s)\n", verdict, ms(r.DurationMS))
	renderCheckNotes(w, r)
	v := singleView(r)
	renderCheckRuns(w, v)
	renderBlockedHosts(w, v, true)
	renderCoverageText(w, "  ", v.coverage)
	if r.Kept {
		fmt.Fprintf(w, "  forks kept: %s\n", strings.Join(r.Forks, ", "))
	}
	if v.failed {
		fmt.Fprintf(w, "  error (%s): %s\n", r.Scenarios[0].Error.Code, strings.ReplaceAll(terminalText(r.Scenarios[0].Error.Message), "\n", "\n    "))
		renderFailedOutputs(w, v)
	}
	if v.showDiff() {
		fmt.Fprintln(w)
		renderDiffWithSummary(w, withoutShown(r.Diff, r.Warnings), v.summary)
	} else if r.Expectations == nil {
		renderSummaryText(w, v.summary)
	}
}

func renderChecks(w io.Writer, r *engine.CheckResult) {
	failed, changed := 0, 0
	for _, s := range r.Scenarios {
		if s.Error != nil {
			failed++
		}
		if s.Changed {
			changed++
		}
	}
	n := len(r.Scenarios)
	var verdict string
	switch {
	case failed > 0:
		verdict = fmt.Sprintf("%d of %d scenarios FAILED", failed, n)
	case r.Expectations != nil && r.Expectations.AsExpected:
		verdict = fmt.Sprintf("behavior as expected in all %d scenarios", n) + stillClockCaveat(r.Scenarios)
	case r.Expectations != nil:
		verdict = "UNEXPECTED behavior"
	case changed > 0:
		verdict = fmt.Sprintf("CHANGED behavior in %d of %d scenarios", changed, n)
	default:
		verdict = fmt.Sprintf("same behavior in all %d scenarios", n) + stillClockCaveat(r.Scenarios)
	}
	fmt.Fprintf(w, "check: %s (%s)\n", verdict, ms(r.DurationMS))
	renderCheckNotes(w, r)
	if anyBlockedHosts(r) {
		fmt.Fprintf(w, "  %s, listed by scenario below:\n    "+blockedMeaning+"\n", blockedCalls, "")
	}
	if r.Expectations == nil {
		renderSummaryText(w, checkEffectiveSummary(r))
	}
	renderCoverageText(w, "  ", r.Coverage)
	if e := r.Expectations; e != nil {
		for _, u := range e.Unmet {
			if u.Scenario == "" {
				fmt.Fprintf(w, "  unmet expectation %s: %s: %s (%d more expected)\n    %s\n", u.Expectation, u.Section, unmetLabel(u), u.Remaining, u.Reason)
			}
		}
	}
	for _, s := range r.Scenarios {
		fmt.Fprintf(w, "\nscenario %s: %s (%s)\n", terminalName(s.Name), scenarioVerdict(s), ms(s.DurationMS))
		if s.Error != nil {
			fmt.Fprintf(w, "  error (%s): %s\n", s.Error.Code, strings.ReplaceAll(terminalText(s.Error.Message), "\n", "\n    "))
		}
		v := scenarioView(r, s)
		renderCheckRuns(w, v)
		renderBlockedHosts(w, v, false)
		renderCoverageText(w, "  ", v.coverage)
		if s.Kept && len(s.Forks) > 0 {
			fmt.Fprintf(w, "  forks kept: %s\n", strings.Join(s.Forks, ", "))
		}
		if v.failed {
			renderFailedOutputs(w, v)
		}
		if v.showDiff() {
			fmt.Fprintln(w)
			renderDiffWithSummary(w, withoutShown(s.Diff, r.Warnings), v.summary)
		}
	}
}

func renderCoverageText(w io.Writer, pad string, cov *engine.Coverage) {
	if cov == nil || cov.Empty() {
		return
	}
	if cov.Incomplete {
		fmt.Fprintf(w, "%scoverage status: incomplete (coverage data missing for one or more scenarios or call logs)\n", pad)
	}
	if len(cov.Endpoints) > 0 {
		parts := make([]string, len(cov.Endpoints))
		for i, ep := range cov.Endpoints {
			parts[i] = fmt.Sprintf("%s %s (%s x%d)", terminalName(ep.Method), terminalName(ep.Path), intSliceText(ep.Statuses), ep.Count)
		}
		fmt.Fprintf(w, "%scoverage endpoints: %s\n", pad, strings.Join(parts, ", "))
	}
	if !cov.TablesObserved {
		if cov.Incomplete {
			fmt.Fprintf(w, "%scoverage tables: unavailable (coverage incomplete)\n", pad)
		} else {
			fmt.Fprintf(w, "%scoverage tables: unavailable\n", pad)
		}
	} else {
		if len(cov.Tables) > 0 {
			parts := make([]string, len(cov.Tables))
			for i, t := range cov.Tables {
				parts[i] = fmt.Sprintf("%s (%s)", terminalName(t.Name), tableOpsText(t))
			}
			fmt.Fprintf(w, "%scoverage tables written: %s\n", pad, strings.Join(parts, ", "))
		}
		if len(cov.UntouchedTables) > 0 {
			names := make([]string, len(cov.UntouchedTables))
			for i, n := range cov.UntouchedTables {
				names[i] = terminalName(n)
			}
			fmt.Fprintf(w, "%scoverage untouched tables: %s\n", pad, strings.Join(names, ", "))
		}
	}
	if len(cov.Fakes) > 0 {
		parts := make([]string, len(cov.Fakes))
		for i, f := range cov.Fakes {
			parts[i] = fmt.Sprintf("%s (%s)", terminalName(f.Name), fakeCountsText(f))
		}
		fmt.Fprintf(w, "%scoverage fakes exercised: %s\n", pad, strings.Join(parts, ", "))
	}
	if len(cov.UnusedFakes) > 0 {
		names := make([]string, len(cov.UnusedFakes))
		for i, n := range cov.UnusedFakes {
			names[i] = terminalName(n)
		}
		fmt.Fprintf(w, "%scoverage unused fakes: %s\n", pad, strings.Join(names, ", "))
	}
}

func intSliceText(nums []int) string {
	parts := make([]string, len(nums))
	for i, n := range nums {
		parts[i] = fmt.Sprint(n)
	}
	return strings.Join(parts, "/")
}

func tableOpsText(t engine.TableCoverage) string {
	var parts []string
	if t.Inserts > 0 {
		parts = append(parts, fmt.Sprintf("+%d", t.Inserts))
	}
	if t.Updates > 0 {
		parts = append(parts, fmt.Sprintf("~%d", t.Updates))
	}
	if t.Deletes > 0 {
		parts = append(parts, fmt.Sprintf("-%d", t.Deletes))
	}
	return strings.Join(parts, " ")
}

func fakeCountsText(f engine.FakeCoverage) string {
	var parts []string
	if f.Requests > 0 {
		parts = append(parts, fmt.Sprintf("%d req", f.Requests))
	}
	if f.Webhooks > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", f.Webhooks, pluralForm(f.Webhooks, "webhook", "webhooks")))
	}
	return strings.Join(parts, ", ")
}

func scenarioVerdict(s engine.ScenarioCheckResult) string {
	switch {
	case s.Error != nil:
		return "FAILED"
	case s.Expectations != nil && s.Expectations.AsExpected:
		return "behavior as expected" + stillClockCaveat([]engine.ScenarioCheckResult{s})
	case s.Expectations != nil:
		return "UNEXPECTED behavior"
	case s.Changed:
		return "CHANGED behavior"
	}
	return "same behavior" + stillClockCaveat([]engine.ScenarioCheckResult{s})
}

func stillClockCaveat(scenarios []engine.ScenarioCheckResult) string {
	varied := false
	for _, s := range scenarios {
		if s.StillClock != nil && !s.StillClock.Compared && s.StillClock.Reason != engine.ClockStepSet {
			return ", but same-second bugs were NOT tested"
		}
		varied = varied || s.StillClock != nil && s.StillClock.Unconfirmed > 0
	}
	if varied {
		return ", but results varied when requests shared the same second"
	}
	return ""
}

func renderFailedOutputs(w io.Writer, v checkView) {
	for _, side := range []struct {
		name string
		run  *engine.RunResult
	}{{"base", v.base}, {"branch", v.branch}, {"control", v.control}} {
		if side.run != nil && !side.run.OK && strings.TrimSpace(side.run.Output) != "" {
			fmt.Fprintf(w, "  %s output:\n%s\n", side.name, indent(terminalText(strings.ReplaceAll(side.run.Output, "\r\n", "\n"))))
		}
	}
}

func saysScenarioError(r *engine.CheckResult, warning string) bool {
	return slices.ContainsFunc(r.Scenarios, func(s engine.ScenarioCheckResult) bool {
		return s.Error != nil && warning == engine.ScenarioWarning(s.Name, s.Error)
	})
}

func renderCheckNotes(w io.Writer, r *engine.CheckResult) {
	if r.SnapshotRebuiltReason != "" {
		fmt.Fprintf(w, "  snapshot rebuilt: %s\n", r.SnapshotRebuiltReason)
	}
	if r.Cost != nil && r.Cost.ForksCreated > 0 {
		fmt.Fprintf(w, "  cost: %d %s (%d pooled, %s), peak disk %s\n", r.Cost.ForksCreated, pluralForm(r.Cost.ForksCreated, "fork", "forks"), r.Cost.PooledForks, r.Cost.CloneMethod, formatBytes(r.Cost.PeakDiskBytes))
	}
	for _, warning := range r.Warnings {
		if !saysScenarioError(r, warning) {
			fmt.Fprintf(w, "  warning: %s\n", warning)
		}
	}
}

func renderCheckRuns(w io.Writer, v checkView) {
	for _, side := range []struct {
		name string
		run  *engine.RunResult
	}{{"base", v.base}, {"branch", v.branch}, {"control", v.control}} {
		if side.run == nil {
			continue
		}
		status := "ok"
		if !side.run.OK {
			status = "FAILED"
		}
		ended := fmt.Sprintf("%s (exit %d)", status, side.run.ExitCode)
		if side.run.Error != "" {
			ended = "did not finish"
		}
		wait := ""
		if side.run.Cost != nil && side.run.Cost.Timings.WaitMS > 0 {
			wait = fmt.Sprintf(", wait %s", ms(side.run.Cost.Timings.WaitMS))
		}
		fmt.Fprintf(w, "  %-7s scenario %s in %s%s, code %s\n", side.name, ended, ms(side.run.DurationMS), wait, side.run.CodeDir)
	}
	if s := viewControlSummary(v); s != "" {
		fmt.Fprintf(w, "  %s\n", s)
	}
	if s := stillClockSummary(v); s != "" {
		fmt.Fprintf(w, "  %s\n", s)
	}
}

func stillClockSummary(v checkView) string {
	if v.still == nil || v.failed {
		return ""
	}
	const ran = "same-second check: ran both sides again with the clock standing still"
	unclear := ""
	if n := v.still.Unclear; n > 0 {
		unclear = fmt.Sprintf("; %d of the changed values %s different from the usual runs, which time or chance alone can cause", n, pluralForm(n, "was", "were"))
	}
	n := v.still.Differences
	if v.still.OutcomeChanged {
		n++
	}
	switch {
	case v.still.Reason == engine.ClockStepSet:
		return "same-second check: not run, because doppel.json sets clock_step, so same-second bugs were not tested"
	case !v.still.Compared:
		return ran + ", but " + v.still.Reason + "; same-second bugs were not tested"
	case n > 0:
		return fmt.Sprintf("%s; %d more %s (marked below)%s", ran, n, pluralForm(n, "difference", "differences"), unclear)
	case v.still.Unconfirmed > 0:
		return ran + "; results varied between runs of the same code" + unclear
	}
	return ran + "; nothing more differed" + unclear
}

func controlSummary(r *engine.CheckResult) string { return viewControlSummary(singleView(r)) }

func viewControlSummary(v checkView) string {
	if v.failed {
		return ""
	}
	if v.control == nil {
		if v.controlMode == engine.ControlAuto && v.diff != nil {
			if v.endedDifferently() {
				return "control (auto): not run, because only the way the scenario ended differed"
			}
			return "control (auto): not needed, nothing differed without one"
		}
		return ""
	}
	if v.diff == nil {
		return ""
	}
	if v.controlUnused() {
		return "control: not used, because it ended differently from base"
	}
	noise := len(v.diff.Noise)
	switch {
	case noise == 0:
		return "control: learned no ignorable noise; the verdict is the same without it"
	case v.controlChangedOutcome:
		return fmt.Sprintf("control: ignored %d noisy %s (listed below); without the control this check would have reported changed behavior", noise, pluralForm(noise, "field", "fields"))
	default:
		return fmt.Sprintf("control: ignored %d noisy %s (listed below); the verdict is the same without it", noise, pluralForm(noise, "field", "fields"))
	}
}

const stillClockByDefault = true
