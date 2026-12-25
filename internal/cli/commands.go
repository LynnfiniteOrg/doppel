package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
)

func (c *cmd) snapshot(ctx context.Context, args []string) int {
	replace := c.fs.Bool("replace", false, "")
	recordHTTP := c.fs.Bool("record", false, "")
	pos, err := c.parse(args, 0, 1)
	if err != nil {
		return c.fail(err)
	}
	name := "base"
	if len(pos) == 1 {
		name = pos[0]
	}
	p, exit, done := c.open(ctx, nil)
	if done {
		return exit
	}
	growFDTable()
	m, err := p.Snapshot(ctx, name, engine.SnapshotOptions{Replace: *replace, RecordHTTP: *recordHTTP})
	if err != nil {
		return c.fail(err)
	}
	return c.print(m, func(w io.Writer) {
		fmt.Fprintf(w, "snapshot %s built in %s\n", m.Name, ms(m.DurationMS))
		for _, t := range slices.Sorted(maps.Keys(m.Rows)) {
			fmt.Fprintf(w, "  %-24s %d rows\n", t, m.Rows[t])
		}
		if m.Files > 0 {
			fmt.Fprintf(w, "  %-24s %d\n", "files", m.Files)
		}
		if len(m.BlockedHosts) > 0 {
			fmt.Fprintf(w, "  blocked calls to hosts doppel doesn't fake: %s\n", strings.Join(m.BlockedHosts, ", "))
		}
		for _, warning := range m.Warnings {
			fmt.Fprintf(w, "  warning: %s\n", warning)
		}
	})
}

func (c *cmd) open(ctx context.Context, alternates map[string]string) (*engine.Project, int, bool) {
	p, err := c.project()
	if err != nil {
		return nil, c.fail(err), true
	}
	handled, exit := c.container(ctx, p, alternates)
	return p, exit, handled
}

func (c *cmd) fork(ctx context.Context, args []string) int {
	pos, err := c.parse(args, 2, 2)
	if err != nil {
		return c.fail(err)
	}
	p, exit, done := c.open(ctx, nil)
	if done {
		return exit
	}
	m, err := p.Fork(ctx, pos[0], pos[1])
	if err != nil {
		return c.fail(err)
	}
	return c.print(m, func(w io.Writer) {
		extra := ""
		if m.Pooled {
			extra += ", pooled"
		}
		if m.DiskBytes > 0 {
			extra += ", " + formatBytes(m.DiskBytes)
		}
		fmt.Fprintf(w, "fork %s from %s (%s%s, %.1f ms)\n", m.Name, m.Snapshot, m.Method, extra, m.DurationMS)
		renderStaleness(w, m.Stale, m.StaleInputs)
	})
}

func (c *cmd) flagIntPtr(name string, target *int) *int {
	set := false
	c.fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	if !set {
		return nil
	}
	v := *target
	return &v
}

func (c *cmd) run(ctx context.Context, args []string) int {
	scenario := c.fs.String("scenario", "", "")
	code := c.fs.String("code", "", "")
	maxConcurrent := c.fs.Int("max-concurrent-runs", 0, "")
	format := c.fs.String("format", "text", "")
	pos, err := c.parse(args, 1, 1)
	if err != nil {
		return c.fail(err)
	}
	maxRuns := c.flagIntPtr("max-concurrent-runs", maxConcurrent)
	if maxRuns != nil && (*maxRuns < 0 || *maxRuns > config.MaxConcurrentRunsLimit) {
		return c.fail(&engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("--max-concurrent-runs must be between 0 and %d", config.MaxConcurrentRunsLimit)})
	}
	if err := c.validateFormat(*format); err != nil {
		return c.fail(err)
	}
	p, exit, done := c.open(ctx, map[string]string{"code": *code})
	if done {
		return exit
	}
	growFDTable()
	r, err := p.RunWithOptions(ctx, pos[0], engine.RunOptions{Scenario: *scenario, Code: *code, MaxConcurrentRuns: maxRuns})
	if err != nil {
		if r == nil {
			return c.fail(err)
		}
		if *format == "markdown" {
			hideRun(c.stdout, r, func(w io.Writer, r *engine.RunResult) { renderRunErrorMarkdown(w, r, err) })
			return ExitError
		}
		if !c.g.json {
			fmt.Fprintf(c.stderr, "doppel: run %d on fork %s: logs in %s\n", r.Run, r.Fork, r.Dir)
		}
		return c.failWith(err, map[string]any{"run": r})
	}
	report := func(w io.Writer, r *engine.RunResult) {
		if *format == "markdown" {
			renderRunMarkdown(w, r)
			return
		}
		fmt.Fprintf(w, "run %d of %s on fork %s: %s (exit %d) in %s\n", r.Run, r.Scenario, r.Fork, runStatus(r), r.ExitCode, ms(r.DurationMS))
		if r.Cost != nil {
			if r.Cost.Timings.WaitMS > 0 {
				fmt.Fprintf(w, "  wait: %s\n", ms(r.Cost.Timings.WaitMS))
			}
			if r.Cost.DiskAfterBytes > 0 {
				fmt.Fprintf(w, "  disk: %s (%s delta, %s peak)\n", formatBytes(r.Cost.DiskAfterBytes), formatDeltaBytes(r.Cost.DiskDeltaBytes), formatBytes(r.Cost.PeakDiskBytes))
			}
		}
		services := make([]string, 0, len(r.Calls))
		for s, n := range r.Calls {
			services = append(services, fmt.Sprintf("%s %d", s, n))
		}
		sort.Strings(services)
		fmt.Fprintf(w, "  calls recorded: %s\n", strings.Join(services, ", "))
		if len(r.BlockedHosts) > 0 {
			fmt.Fprintf(w, "  blocked %d calls to hosts doppel doesn't fake: %s\n", r.Calls["blocked"], strings.Join(r.BlockedHosts, ", "))
		}
		if r.Stray > 0 {
			fmt.Fprintf(w, "  ignored %d requests from outside the run (see stray.jsonl)\n", r.Stray)
		}
		if r.AppExited {
			fmt.Fprintln(w, "  warning: the app exited during the run")
		}
		for _, warning := range r.Warnings {
			fmt.Fprintf(w, "  warning: %s\n", warning)
		}
		if !r.OK {
			fmt.Fprintf(w, "  scenario output:\n%s\n", indent(r.Output))
		}
		renderCoverageText(w, "  ", r.Coverage)
		fmt.Fprintf(w, "  logs: %s\n", r.Dir)
	}
	c.print(r, func(w io.Writer) { hideRun(w, r, report) })
	if !r.OK {
		return ExitNegative
	}
	return ExitOK
}

func (c *cmd) diff(ctx context.Context, args []string) int {
	control := c.fs.String("control", "", "")
	expectFile := &expectFlag{}
	c.fs.Var(expectFile, "expect", "")
	format := c.fs.String("format", "text", "")
	pos, err := c.parse(args, 2, 2)
	if err != nil {
		return c.fail(err)
	}
	if err := c.validateFormat(*format); err != nil {
		return c.fail(err)
	}
	expect, err := loadExpect(expectFile.path)
	if err != nil {
		return c.fail(err)
	}
	p, exit, done := c.open(ctx, nil)
	if done {
		return exit
	}
	r, err := p.DiffWithExpect(ctx, pos[0], pos[1], *control, expect)
	if err != nil {
		return c.fail(err)
	}
	c.print(r, func(w io.Writer) {
		if *format == "markdown" {
			hideReport(w, r, renderMarkdown)
		} else {
			hideReport(w, r, renderDiff)
		}
	})
	if (r.Expectations != nil && !r.Expectations.AsExpected) || (r.Expectations == nil && !r.Equal) {
		return ExitNegative
	}
	return ExitOK
}

func (c *cmd) list(ctx context.Context, args []string) int {
	if _, err := c.parse(args, 0, 0); err != nil {
		return c.fail(err)
	}
	p, exit, done := c.open(ctx, nil)
	if done {
		return exit
	}
	l, err := p.List()
	if err != nil {
		return c.fail(err)
	}
	return c.print(l, func(w io.Writer) {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "SNAPSHOT\tSTATE\tDISK\tCREATED\tSTALE")
		for _, s := range l.Snapshots {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", s.Name, s.State.Type, formatBytes(s.DiskBytes), s.CreatedAt.Local().Format(time.DateTime), staleText(s.Stale, s.StaleInputs))
		}
		fmt.Fprintln(tw, "\nFORK\tSNAPSHOT\tRUNS\tFAILED\tDISK\tCREATED\tSTALE")
		for _, f := range l.Forks {
			fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\t%s\t%s\n", f.Name, f.Snapshot, f.Runs, f.FailedRuns, formatBytes(f.DiskBytes), f.CreatedAt.Local().Format(time.DateTime), staleText(f.Stale, f.StaleInputs))
		}
		if len(l.Pool) > 0 {
			fmt.Fprintln(tw, "\nPOOL\tREADY\tTARGET\tSTALE_ENTRIES\tDISK\tSTALE")
			for _, st := range l.Pool {
				fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%s\t%s\n", st.Snapshot, st.Ready, st.Target, st.StaleEntries, formatBytes(st.DiskBytes), staleText(st.Stale, st.StaleInputs))
			}
		}
		tw.Flush()
	})
}

func (c *cmd) rm(ctx context.Context, args []string) int {
	snapshot := c.fs.String("snapshot", "", "")
	pos, err := c.parse(args, 0, -1)
	if err != nil {
		return c.fail(err)
	}
	if (*snapshot == "") == (len(pos) == 0) {
		return c.fail(&engine.Error{Code: engine.ErrUsage, Message: "pass fork names, or --snapshot <name>"})
	}
	p, exit, done := c.open(ctx, nil)
	if done {
		return exit
	}
	removed := map[string][]string{"forks": {}, "snapshots": {}}
	if *snapshot != "" {
		if err := p.RemoveSnapshot(ctx, *snapshot); err != nil {
			return c.fail(err)
		}
		removed["snapshots"] = append(removed["snapshots"], *snapshot)
	}
	if len(pos) > 0 {
		forks, err := p.RemoveForks(pos...)
		removed["forks"] = forks
		if err != nil {
			return c.failWith(err, map[string]any{"removed": removed})
		}
	}
	return c.print(map[string]any{"removed": removed}, func(w io.Writer) {
		for _, kind := range []string{"snapshots", "forks"} {
			for _, n := range removed[kind] {
				fmt.Fprintf(w, "removed %s %s\n", strings.TrimSuffix(kind, "s"), n)
			}
		}
	})
}

func (c *cmd) check(ctx context.Context, args []string) int {
	expectFile := &expectFlag{}
	c.fs.Var(expectFile, "expect", "")
	code := c.fs.String("code", "", "")
	base := c.fs.String("base", "", "")
	snapshot := c.fs.String("snapshot", "base", "")
	var scenarios []string
	c.fs.Func("scenario", "", func(name string) error {
		if name != "" {
			scenarios = append(scenarios, name)
		}
		return nil
	})
	parallel := c.fs.Int("parallel", engine.DefaultCheckParallel(), "")
	maxConcurrent := c.fs.Int("max-concurrent-runs", 0, "")
	keep := c.fs.Bool("keep", false, "")
	allowStale := c.fs.Bool("allow-stale", false, "")
	format := c.fs.String("format", "text", "")
	control := controlFlag(engine.ControlOff)
	c.fs.Var(&control, "control", "")
	if _, err := c.parse(optionalValue(args, "control", engine.ControlAlways), 0, 0); err != nil {
		return c.fail(err)
	}
	if err := c.validateFormat(*format); err != nil {
		return c.fail(err)
	}
	if *parallel < 1 {
		return c.fail(&engine.Error{Code: engine.ErrUsage, Message: "--parallel must be at least 1"})
	}
	maxRuns := c.flagIntPtr("max-concurrent-runs", maxConcurrent)
	if maxRuns != nil && (*maxRuns < 0 || *maxRuns > config.MaxConcurrentRunsLimit) {
		return c.fail(&engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("--max-concurrent-runs must be between 0 and %d", config.MaxConcurrentRunsLimit)})
	}
	expect, err := loadExpect(expectFile.path)
	if err != nil {
		return c.fail(err)
	}
	if *code == "" {
		return c.fail(&engine.Error{Code: engine.ErrUsage, Message: "check needs --code <dir>: the checkout to check"})
	}
	p, exit, done := c.open(ctx, map[string]string{"code": *code, "base": *base})
	if done {
		return exit
	}
	growFDTable()
	r, err := p.Check(ctx, engine.CheckOptions{Snapshot: *snapshot, Scenarios: scenarios, Parallel: *parallel, Code: *code, Base: *base, Keep: *keep, Expect: expect, AllowStale: *allowStale, Control: string(control), MaxConcurrentRuns: maxRuns, StillClock: stillClockByDefault})
	report := func(w io.Writer) {
		if *format == "markdown" {
			hideCheck(w, r, renderCheckMarkdown)
		} else {
			hideCheck(w, r, renderCheck)
		}
	}
	if err != nil {
		if r == nil {
			return c.fail(err)
		}
		if !c.g.json && (len(r.Scenarios) > 1 || r.Diff != nil) {
			report(c.stdout)
		}
		if kept := keptForks(r); !c.g.json && len(kept) > 0 {
			fmt.Fprintf(c.stderr, "doppel: check failed; forks kept for their logs: %s\n", strings.Join(kept, ", "))
		}
		return c.failWith(err, map[string]any{"check": r})
	}
	c.print(r, report)
	return checkExit(r)
}

type controlFlag string

func (f *controlFlag) String() string { return string(*f) }

func (f *controlFlag) Set(s string) error {
	switch s {
	case engine.ControlAuto, engine.ControlAlways, engine.ControlOff:
		*f = controlFlag(s)
	case "true":
		*f = engine.ControlAlways
	case "false":
		*f = engine.ControlOff
	default:
		return fmt.Errorf("want auto, always or off")
	}
	return nil
}

func optionalValue(args []string, name, bare string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a != "--"+name && a != "-"+name {
			out = append(out, a)
			continue
		}
		if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			out = append(out, a+"="+args[i+1])
			i++
		} else {
			out = append(out, a+"="+bare)
		}
	}
	return out
}

func pluralForm(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func (c *cmd) prune(ctx context.Context, args []string) int {
	olderThan := c.fs.String("older-than", "", "")
	dryRun := c.fs.Bool("dry-run", false, "")
	if _, err := c.parse(args, 0, 0); err != nil {
		return c.fail(err)
	}
	age, err := parseAge(*olderThan)
	if err != nil {
		return c.fail(&engine.Error{Code: engine.ErrUsage, Message: err.Error()})
	}
	p, exit, done := c.open(ctx, nil)
	if done {
		return exit
	}
	r, err := p.Prune(age, *dryRun)
	if err != nil {
		if r == nil {
			return c.fail(err)
		}
		return c.failWith(err, map[string]any{"prune": r})
	}
	return c.print(r, func(w io.Writer) {
		verb := "removed"
		if r.DryRun {
			verb = "would remove"
		}
		if len(r.Removed) == 0 {
			fmt.Fprintf(w, "no forks unused since %s\n", r.Cutoff.Local().Format(time.DateTime))
		}
		for _, f := range r.Removed {
			fmt.Fprintf(w, "%s fork %s (last used %s)\n", verb, f.Name, f.LastUsed.Local().Format(time.DateTime))
		}
		for _, f := range r.Skipped {
			fmt.Fprintf(w, "skipped fork %s: in use\n", f.Name)
		}
	})
}

const durationOverflowGuardDays = 100000

func parseAge(s string) (time.Duration, error) {
	if s == "" {
		return 0, fmt.Errorf("prune needs --older-than, such as 7d or 12h")
	}
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.ParseFloat(days, 64)
		if err != nil || !(n > 0 && n < durationOverflowGuardDays) {
			return 0, fmt.Errorf("--older-than %q: want a positive duration such as 7d or 12h", s)
		}
		return time.Duration(n * 24 * float64(time.Hour)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("--older-than %q: want a positive duration such as 7d or 12h", s)
	}
	return d, nil
}

func runStatus(r *engine.RunResult) string {
	if r.OK {
		return "ok"
	}
	return "FAILED"
}

func ms(n int64) string { return (time.Duration(n) * time.Millisecond).String() }

func indent(s string) string {
	return "    " + strings.ReplaceAll(s, "\n", "\n    ")
}

func staleText(stale inputs.Staleness, changes []inputs.Change) string {
	switch stale {
	case inputs.Fresh:
		return "false"
	case inputs.Stale:
		return "true (" + inputs.Summary(changes) + ")"
	default:
		return "unknown"
	}
}
func renderStaleness(w io.Writer, stale inputs.Staleness, changes []inputs.Change) {
	if stale == inputs.Stale {
		fmt.Fprintf(w, "  warning: snapshot is stale (%s)\n", inputs.Summary(changes))
	}
	if stale == inputs.Unknown {
		fmt.Fprintln(w, "  snapshot staleness: unknown")
	}
}
