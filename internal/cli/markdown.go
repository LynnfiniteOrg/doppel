package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
)

func mdText(s string) string {
	s = strings.NewReplacer("\n", " ", "\r", " ", "\t", " ").Replace(s)
	s = escapeControls(s, false)
	s = html.EscapeString(s)
	return strings.NewReplacer("\\", "\\\\", "`", "\\`", "*", "\\*", "_", "\\_", "[", "\\[", "]", "\\]", "|", "&#124;").Replace(s)
}

func markdownDetails(w io.Writer, label string, value any) {
	data, _ := json.MarshalIndent(value, "", "  ")
	fmt.Fprintf(w, "<details>\n<summary>%s</summary>\n\n", html.EscapeString(strings.NewReplacer("\n", " ", "\r", " ").Replace(label)))
	markdownCode(w, "json", string(data))
	fmt.Fprint(w, "</details>\n\n")
}

type fieldDiff struct{ where, text string }

func markdownDetailsWithDiffs(w io.Writer, label string, value any) {
	var diffs []fieldDiff
	take := func(fields []diff.Field, key map[string]any) []diff.Field {
		var out []diff.Field
		for i, f := range fields {
			if f.Text == "" {
				continue
			}
			if out == nil {
				out = slices.Clone(fields)
			}
			out[i].Text = ""
			diffs = append(diffs, fieldDiff{fieldWhere(fmt.Sprint(f.Path), key), f.Text})
		}
		if out == nil {
			return fields
		}
		return out
	}
	switch v := value.(type) {
	case []diff.RowDiff:
		rows := slices.Clone(v)
		for i := range rows {
			rows[i].Fields = take(rows[i].Fields, rows[i].Key)
		}
		value = rows
	case diff.ItemDiff:
		v.Fields = take(v.Fields, nil)
		value = v
	case map[string]any:
		fields, _ := v["fields"].([]any)
		key, _ := v["key"].(map[string]any)
		var out []any
		for i, f := range fields {
			field, _ := f.(map[string]any)
			text, _ := field["text"].(string)
			if text == "" {
				continue
			}
			if out == nil {
				out = slices.Clone(fields)
			}
			stripped := maps.Clone(field)
			delete(stripped, "text")
			out[i] = stripped
			diffs = append(diffs, fieldDiff{fieldWhere(fmt.Sprint(field["path"]), key), text})
		}
		if out != nil {
			v = maps.Clone(v)
			v["fields"] = out
			value = v
		}
	}
	markdownDetails(w, label, value)
	for _, d := range diffs {
		fmt.Fprintf(w, "%s, line diff:\n\n", d.where)
		markdownCode(w, "diff", d.text)
	}
}

func fieldWhere(path string, key map[string]any) string {
	if len(key) > 0 {
		return "Row " + mdText(keyText(key)) + ", field " + mdText(path)
	}
	return "Field " + mdText(path)
}

func safeFence(data string) string {
	longest, run := 0, 0
	for _, c := range data {
		if c == '`' {
			run++
			if run > longest {
				longest = run
			}
		} else {
			run = 0
		}
	}
	return strings.Repeat("`", max(3, longest+1))
}

func markdownCode(w io.Writer, language, data string) {
	fence := safeFence(data)
	fmt.Fprintf(w, "%s%s\n%s\n%s\n\n", fence, language, strings.TrimSuffix(data, "\n"), fence)
}

func renderMarkdown(w io.Writer, r *diff.Report) {
	if r.Expectations != nil {
		markdownExpectationVerdict(w, r.Expectations, nil)
	} else if r.Equal {
		fmt.Fprintln(w, "**Same behavior.**")
	} else {
		fmt.Fprintln(w, "**Behavior changed.**")
	}
	fmt.Fprintln(w, "\nComparisons below use base (a) and branch (b).")
	markdownSections(w, r)
}

func renderCheckMarkdown(w io.Writer, r *engine.CheckResult) {
	if len(r.Scenarios) > 1 {
		renderChecksMarkdown(w, r)
		return
	}
	if checkIncomplete(r) {
		fmt.Fprintf(w, "**Check incomplete (`%s`).**\n", r.Scenarios[0].Error.Code)
	} else if r.Expectations != nil {
		markdownExpectationVerdict(w, r.Expectations, r.Scenarios)
	} else if r.Changed {
		fmt.Fprintln(w, "**Behavior changed.**")
	} else {
		fmt.Fprintf(w, "**Same behavior%s.**\n", stillClockCaveat(r.Scenarios))
	}
	markdownCheckWarnings(w, r.Warnings)
	if v := singleView(r); v.showDiff() {
		v.diff = withoutShown(v.diff, r.Warnings)
		markdownCheckBody(w, v, 2)
	} else {
		fmt.Fprintf(w, "\nScenario exits: %s.\n", markdownExits(v, true))
		markdownBlockedHosts(w, v, true)
	}
}

func markdownCheckWarnings(w io.Writer, warnings []string) {
	for i, warning := range warnings {
		if i == 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "- Warning: %s\n", mdText(warning))
	}
}

func renderChecksMarkdown(w io.Writer, r *engine.CheckResult) {
	failed, changed := 0, 0
	for _, s := range r.Scenarios {
		if s.Error != nil {
			failed++
		}
		if s.Changed {
			changed++
		}
	}
	switch {
	case failed > 0:
		fmt.Fprintln(w, "**Check incomplete.**")
	case r.Expectations != nil:
		markdownExpectationVerdict(w, r.Expectations, r.Scenarios)
	case r.Changed:
		fmt.Fprintln(w, "**Behavior changed.**")
	default:
		fmt.Fprintf(w, "**Same behavior%s.**\n", stillClockCaveat(r.Scenarios))
	}
	fmt.Fprintf(w, "\n%s: %d changed, %d failed.\n\n", plural(len(r.Scenarios), "scenario"), changed, failed)
	fmt.Fprint(w, "| Scenario | Result | Scenario exits |\n|---|---|---|\n")
	for _, s := range r.Scenarios {
		fmt.Fprintf(w, "| %s | %s | %s |\n", mdText(s.Name), markdownScenarioResult(s), markdownExits(scenarioView(r, s), false))
	}
	markdownCheckWarnings(w, slices.DeleteFunc(slices.Clone(r.Warnings), func(warning string) bool { return saysScenarioError(r, warning) }))
	if anyBlockedHosts(r) {
		fmt.Fprintf(w, "\n**B%s** are listed by scenario below.\n", blockedCalls[1:])
		markdownBlockedMeaning(w)
	}
	if r.Expectations == nil {
		if sum := checkEffectiveSummary(r); sum != nil && len(sum.Top) > 0 {
			markdownSummary(w, sum, "##")
		}
	}
	if r.Coverage != nil && !r.Coverage.Empty() {
		fmt.Fprintln(w)
		markdownCoverage(w, r.Coverage, "##")
	}
	if e := r.Expectations; e != nil {
		var unmet []diff.UnmetExpectation
		for _, u := range e.Unmet {
			if u.Scenario == "" {
				unmet = append(unmet, u)
			}
		}
		if len(unmet) > 0 {
			fmt.Fprintf(w, "\n## Unmet expectations\n\n%d unmet, not limited to a scenario.\n\n", len(unmet))
			for _, u := range unmet {
				markdownDetails(w, u.Expectation+": "+u.Section+": "+unmetLabel(u)+" ("+u.Reason+")", u)
			}
		}
	}
	for _, s := range r.Scenarios {
		fmt.Fprintf(w, "\n## Scenario: %s\n\n", mdText(s.Name))
		switch {
		case s.Error != nil && (s.Error.Code == engine.ErrScenarioFailed || s.Error.Code == engine.ErrControlFailed):
			fmt.Fprintf(w, "**Error: %s.** %s\n", mdText(string(s.Error.Code)), mdText(s.Error.Message))
		case s.Error != nil:

			fmt.Fprintf(w, "**Error: %s.** The JSON output and the kept forks' run logs have the details.\n", mdText(string(s.Error.Code)))
		case s.Expectations != nil:
			markdownExpectationVerdict(w, s.Expectations, []engine.ScenarioCheckResult{s})
		case s.Changed:
			fmt.Fprintln(w, "**Behavior changed.**")
		default:
			fmt.Fprintf(w, "**Same behavior%s.**\n", stillClockCaveat([]engine.ScenarioCheckResult{s}))
		}
		if v := scenarioView(r, s); v.showDiff() {
			v.diff = withoutShown(v.diff, r.Warnings)
			markdownCheckBody(w, v, 3)
		} else {
			if exits := markdownExits(v, true); exits != "" {
				fmt.Fprintf(w, "\nScenario exits: %s.\n", exits)
			}
			markdownBlockedHosts(w, v, false)
		}
	}
}

func markdownScenarioResult(s engine.ScenarioCheckResult) string {
	switch {
	case s.Error != nil:
		return "Error: " + mdText(string(s.Error.Code))
	case s.Expectations != nil && s.Expectations.AsExpected:
		return "As expected" + stillClockCaveat([]engine.ScenarioCheckResult{s})
	case s.Expectations != nil:
		return "Unexpected"
	case s.Changed:
		return "Behavior changed"
	}
	return "Same behavior" + stillClockCaveat([]engine.ScenarioCheckResult{s})
}

func markdownExits(v checkView, bold bool) string {
	var exits []string
	for _, run := range []struct {
		name string
		run  *engine.RunResult
	}{{"base", v.base}, {"branch", v.branch}, {"control", v.control}} {
		switch {
		case run.run == nil && run.name == "control":
		case run.run == nil:
			exits = append(exits, run.name+" none")
		case run.run.Error != "":
			exits = append(exits, run.name+" did not finish")
		case bold:
			exits = append(exits, fmt.Sprintf("%s **%d**", run.name, run.run.ExitCode))
		default:
			exits = append(exits, fmt.Sprintf("%s %d", run.name, run.run.ExitCode))
		}
	}
	return strings.Join(exits, ", ")
}

func markdownCheckBody(w io.Writer, v checkView, level int) {
	fmt.Fprintf(w, "\nScenario exits: %s.\n", markdownExits(v, true))
	if s := controlMarkdown(v); s != "" {
		fmt.Fprintf(w, "\n%s\n", s)
	}
	if s := stillClockSummary(v); s != "" {
		fmt.Fprintf(w, "\nS%s.\n", s[1:])
	}
	markdownBlockedHosts(w, v, level == 2)
	report := *v.diff
	report.Warnings = make([]string, len(v.diff.Warnings))

	var pairs []string
	for _, f := range []struct{ fork, role string }{{report.A, "base"}, {report.B, "branch"}, {report.Control, "control"}} {
		if f.fork != "" {
			pairs = append(pairs, "fork "+f.fork+":", f.role+":", "fork "+f.fork+" has ", f.role+" has ")
		}
	}

	for _, f := range []struct{ fork, role string }{{report.A, "base"}, {report.B, "branch"}, {report.Control, "control"}} {
		if f.fork != "" {
			pairs = append(pairs, f.fork, f.role)
		}
	}
	replace := strings.NewReplacer(pairs...)
	for i, warning := range v.diff.Warnings {
		report.Warnings[i] = replace.Replace(warning)
	}
	markdownSectionsAtWithExtras(w, &report, v.summary, v.coverage, level)
}

func controlMarkdown(v checkView) string {
	if v.failed {
		return ""
	}
	if v.control == nil {
		if v.controlMode == engine.ControlAuto {
			if v.endedDifferently() {
				return "Control (auto): not run, because only the way the scenario ended differed."
			}
			return "Control (auto): not needed, nothing differed without one."
		}
		return ""
	}
	if v.controlUnused() {
		return "Control: not used, because it ended differently from base."
	}
	s := "Control: the base code ran a second time, on a control fork. "
	noise := len(v.diff.Noise)
	if noise == 0 {
		return s + "No ignorable noise was learned; the verdict is the same without the control."
	}
	s += fmt.Sprintf("%d %s differed between its two runs and %s ignored as noise (listed under Ignored noise). ",
		noise, pluralForm(noise, "field", "fields"), pluralForm(noise, "is", "are"))
	if v.controlChangedOutcome {
		return s + "**Without the control, this check would have reported a behavior change.**"
	}
	return s + "The verdict is the same without the control."
}

func markdownSections(w io.Writer, r *diff.Report) { markdownSectionsAt(w, r, 2) }

func markdownSectionsAt(w io.Writer, r *diff.Report, level int) {
	markdownSectionsAtWithExtras(w, r, nil, nil, level)
}

func markdownSectionsAtWithExtras(w io.Writer, r *diff.Report, summary *diff.Summary, coverage *engine.Coverage, level int) {
	h := strings.Repeat("#", level)
	if r.Expectations != nil {
		markdownExpectations(w, r.Expectations, h)
		if coverage != nil && !coverage.Empty() {
			markdownCoverage(w, coverage, h)
			if len(r.Noise) > 0 || len(r.Warnings) > 0 || len(r.Notes) > 0 {
				fmt.Fprintln(w)
			}
		}
		markdownNotes(w, r, h)
		return
	}
	if summary == nil {
		summary = r.EffectiveSummary()
	}
	if summary != nil && len(summary.Top) > 0 {
		markdownSummary(w, summary, h)
	}
	fmt.Fprintf(w, "\n%s Database\n\n%d row differences.\n\n", h, len(r.Database))
	tables := map[string][]diff.RowDiff{}
	for _, row := range r.Database {
		tables[row.Table] = append(tables[row.Table], row)
	}
	names := make([]string, 0, len(tables))
	for name := range tables {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		rows := tables[name]
		still := 0
		for _, row := range rows {
			if row.Clock == diff.StillClock {
				still++
			}
		}
		note := ""
		if still > 0 {
			note = fmt.Sprintf(", %d%s", still, diff.ClockNote(diff.StillClock))
		}
		fmt.Fprintf(w, "%s# %s — %d rows%s\n\n", h, mdText(name), len(rows), note)
		markdownDetailsWithDiffs(w, "Row changes in "+name, rows)
	}
	if len(r.Setup) > 0 {
		fmt.Fprintf(w, "%s# Run setup (migrations)\n\n", h)
		markdownDetails(w, "Schema changes and row counts", r.Setup)
	}
	fmt.Fprintf(w, "%s Files\n\n%d file differences.\n\n", h, len(r.Files))
	for _, f := range r.Files {
		fmt.Fprintf(w, "%s# %s%s\n\n", h, mdText(f.Path), diff.ClockNote(f.Clock))

		metadata := f
		metadata.Text = ""
		markdownDetails(w, "File changes", metadata)
		if f.Text != "" {
			markdownCode(w, "diff", f.Text)
		}
	}
	type itemSection struct {
		name  string
		items []diff.ItemDiff
		label func(any) string
	}
	sections := []itemSection{{"Outbound calls", r.Calls, callLabel}, {"Emails", r.Emails, emailLabel}, {"SMS", r.SMS, smsLabel}}
	for _, s := range diff.ExtraSections() {
		if len(r.Extra[s.Name]) > 0 {
			sections = append(sections, itemSection{s.Title, r.Extra[s.Name], sectionLabel(s)})
		}
	}
	sections = append(sections, itemSection{"Responses", r.Responses, callLabel}, itemSection{"Blocked outbound calls", r.Blocked, blockedLabel})
	for _, s := range sections {
		added, missing, changed := 0, 0, 0
		for _, it := range s.items {
			switch it.Change {
			case "only_in_a":
				missing++
			case "only_in_b":
				added++
			default:
				changed++
			}
		}
		fmt.Fprintf(w, "%s %s\n\n%d added, %d missing, %d changed.\n\n", h, s.name, added, missing, changed)
		for _, it := range s.items {
			label := "Changed: " + s.label(it.A)
			if it.Change == "only_in_a" {
				label = "Missing from branch: " + s.label(it.A)
			}
			if it.Change == "only_in_b" {
				label = "Added in branch: " + s.label(it.B)
			}
			markdownDetailsWithDiffs(w, label+diff.NotSentNote(it.A, it.B)+diff.ClockNote(it.Clock), it)
		}
	}
	if coverage != nil && !coverage.Empty() {
		markdownCoverage(w, coverage, h)
		if len(r.Noise) > 0 || len(r.Warnings) > 0 || len(r.Notes) > 0 {
			fmt.Fprintln(w)
		}
	}
	markdownNotes(w, r, h)
}

func markdownSummary(w io.Writer, s *diff.Summary, h string) {
	if s == nil || len(s.Top) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s Summary\n\n", h)
	for _, it := range s.Top {
		prefix := ""
		if it.Scenario != "" {
			prefix = "[" + mdText(it.Scenario) + "] "
		}
		fmt.Fprintf(w, "%d. **[%s]** %s%s\n", it.Rank, mdText(it.Priority), prefix, mdText(it.Text))
	}
	if s.Omitted > 0 {
		fmt.Fprintf(w, "\n... and %d more grouped changes.\n", s.Omitted)
	}
}

func markdownCoverage(w io.Writer, cov *engine.Coverage, h string) {
	if cov == nil || cov.Empty() {
		return
	}
	fmt.Fprintf(w, "%s Coverage\n\n", h)
	if cov.Incomplete {
		fmt.Fprintln(w, "- **Status:** incomplete (coverage data missing for one or more scenarios or call logs)")
	}
	if len(cov.Endpoints) > 0 {
		parts := make([]string, len(cov.Endpoints))
		for i, ep := range cov.Endpoints {
			parts[i] = fmt.Sprintf("%s %s (%s x%d)", mdText(ep.Method), mdText(ep.Path), intSliceText(ep.Statuses), ep.Count)
		}
		fmt.Fprintf(w, "- **Endpoints:** %s\n", strings.Join(parts, ", "))
	}
	if !cov.TablesObserved {
		if cov.Incomplete {
			fmt.Fprintln(w, "- **Tables:** unavailable (coverage incomplete)")
		} else {
			fmt.Fprintln(w, "- **Tables:** unavailable (state dump unavailable)")
		}
	} else {
		if len(cov.Tables) > 0 {
			parts := make([]string, len(cov.Tables))
			for i, t := range cov.Tables {
				parts[i] = fmt.Sprintf("%s (%s)", mdText(t.Name), tableOpsText(t))
			}
			fmt.Fprintf(w, "- **Tables written:** %s\n", strings.Join(parts, ", "))
		}
		if len(cov.UntouchedTables) > 0 {
			names := make([]string, len(cov.UntouchedTables))
			for i, n := range cov.UntouchedTables {
				names[i] = mdText(n)
			}
			fmt.Fprintf(w, "- **Untouched tables:** %s\n", strings.Join(names, ", "))
		}
	}
	if len(cov.Fakes) > 0 {
		parts := make([]string, len(cov.Fakes))
		for i, f := range cov.Fakes {
			parts[i] = fmt.Sprintf("%s (%s)", mdText(f.Name), fakeCountsText(f))
		}
		fmt.Fprintf(w, "- **Fakes exercised:** %s\n", strings.Join(parts, ", "))
	}
	if len(cov.UnusedFakes) > 0 {
		names := make([]string, len(cov.UnusedFakes))
		for i, n := range cov.UnusedFakes {
			names[i] = mdText(n)
		}
		fmt.Fprintf(w, "- **Unused fakes:** %s\n", strings.Join(names, ", "))
	}
}

func markdownNotes(w io.Writer, r *diff.Report, h string) {
	if len(r.Noise) > 0 {
		fmt.Fprintf(w, "%s Ignored noise\n\n", h)
		markdownDetails(w, "Fields differing in the control run", r.Noise)
	}
	if len(r.Notes) > 0 {
		fmt.Fprintf(w, "%s Notes\n\n", h)
		for _, note := range r.Notes {
			fmt.Fprintf(w, "- %s\n", mdText(note))
		}
		fmt.Fprintln(w)
	}
	if len(r.Warnings) > 0 {
		fmt.Fprintf(w, "%s Warnings\n\n", h)
		markdownDetails(w, "Comparison warnings", r.Warnings)
	}
}

func markdownExpectationVerdict(w io.Writer, r *diff.ExpectationResult, scenarios []engine.ScenarioCheckResult) {
	if r.AsExpected {
		fmt.Fprintf(w, "**Behavior as expected%s.**\n", stillClockCaveat(scenarios))
	} else {
		fmt.Fprintln(w, "**Unexpected behavior.**")
	}
}

func markdownExpectations(w io.Writer, r *diff.ExpectationResult, h string) {
	fmt.Fprintf(w, "\n%s Unexpected changes\n\n%s.\n\n", h, plural(len(r.Unexpected), "difference"))
	for _, f := range r.Unexpected {
		markdownDetailsWithDiffs(w, f.Section+": "+findingLabel(f), f.Difference)
	}
	fmt.Fprintf(w, "%s Unmet expectations\n\n%d unmet.\n\n", h, len(r.Unmet))
	for _, u := range r.Unmet {
		markdownDetails(w, u.Expectation+": "+u.Section+": "+unmetLabel(u)+" ("+u.Reason+")", u)
	}
	fmt.Fprintf(w, "%s Expected changes\n\n%s.\n\n", h, plural(len(r.Expected), "difference"))
	for _, f := range r.Expected {
		markdownDetailsWithDiffs(w, f.Section+": "+findingLabel(f.Finding)+" (expected by "+f.Expectation+")", f.Difference)
	}
}

func renderRunMarkdown(w io.Writer, r *engine.RunResult) {
	if r.OK {
		fmt.Fprintln(w, "**Run passed.**")
	} else {
		fmt.Fprintln(w, "**Run failed.**")
	}
	fmt.Fprintf(w, "\nScenario: %s, exit **%d**.\n", mdText(r.Scenario), r.ExitCode)
	listStarted := false
	startList := func() {
		if !listStarted {
			fmt.Fprintln(w)
			listStarted = true
		}
	}
	if len(r.Calls) > 0 {
		startList()
		services := make([]string, 0, len(r.Calls))
		for s, n := range r.Calls {
			services = append(services, fmt.Sprintf("%s %d", mdText(s), n))
		}
		sort.Strings(services)
		fmt.Fprintf(w, "- **Calls recorded:** %s\n", strings.Join(services, ", "))
	}
	if len(r.BlockedHosts) > 0 {
		startList()
		hosts := make([]string, len(r.BlockedHosts))
		for i, h := range r.BlockedHosts {
			hosts[i] = mdText(h)
		}
		fmt.Fprintf(w, "- **Blocked hosts:** %s\n", strings.Join(hosts, ", "))
	}
	if r.Stray > 0 {
		startList()
		fmt.Fprintf(w, "- **Stray requests ignored:** %d\n", r.Stray)
	}
	if r.AppExited {
		startList()
		fmt.Fprintln(w, "- Warning: the app exited during the run")
	}
	for _, warning := range r.Warnings {
		startList()
		fmt.Fprintf(w, "- Warning: %s\n", mdText(sanitizeRunMarkdownWarning(warning, r)))
	}
	if !r.OK && strings.TrimSpace(r.Output) != "" {
		startList()
		fmt.Fprintln(w, "- Scenario output: see JSON output or run logs for details.")
	}
	if r.Coverage != nil && !r.Coverage.Empty() {
		fmt.Fprintln(w)
		markdownCoverage(w, r.Coverage, "##")
	}
}

func renderRunErrorMarkdown(w io.Writer, r *engine.RunResult, err error) {
	code := engine.ErrUnknown
	var e *engine.Error
	if errors.As(err, &e) && e.Code != "" {
		code = e.Code
	}
	fmt.Fprintf(w, "**Run incomplete (`%s`).**\n", mdText(string(code)))
	fmt.Fprintf(w, "\nScenario: %s. Rerun with `--json` or check the run logs for details.\n", mdText(r.Scenario))
	for i, warning := range r.Warnings {
		if i == 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "- Warning: %s\n", mdText(sanitizeRunMarkdownWarning(warning, r)))
	}
}

func sanitizeRunMarkdownWarning(warning string, r *engine.RunResult) string {
	prefixes := [][2]string{
		{"processes run without the native shim, so native code sees the real time:", "processes run without the native shim, so native code sees the real time"},
		{"processes run without the kernel shim, so programs that skip libc, such as statically linked Go binaries, see the real time and randomness:", "processes run without the kernel shim, so programs that skip libc, such as statically linked Go binaries, see the real time and randomness"},
		{"load calls for coverage:", "load calls for coverage failed"},
		{"record active run marker:", "record active run marker failed"},
		{"record run history:", "record run history failed"},
	}
	for _, p := range prefixes {
		if strings.HasPrefix(warning, p[0]) {
			return p[1]
		}
	}
	var paths []string
	if r != nil {
		addPath := func(p string) {
			if p == "" {
				return
			}
			paths = append(paths, p)
			if slash := filepath.ToSlash(p); slash != p {
				paths = append(paths, slash)
			}
		}
		addPath(r.Dir)
		addPath(r.CodeDir)
		if r.Dir != "" {
			runsDir := filepath.Dir(r.Dir)
			if filepath.Base(runsDir) == "runs" {
				forkDir := filepath.Dir(runsDir)
				addPath(forkDir)
				forksDir := filepath.Dir(forkDir)
				if filepath.Base(forksDir) == "forks" {
					addPath(filepath.Dir(forksDir))
				}
			}
		}
		slices.SortFunc(paths, func(a, b string) int { return len(b) - len(a) })
		for _, p := range paths {
			warning = strings.ReplaceAll(warning, p, "<path>")
		}
		if r.Fork != "" {
			warning = strings.ReplaceAll(warning, "fork "+r.Fork, "fork")
		}
	}
	return warning
}

func plural(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}

func (c *cmd) validateFormat(format string) error {
	if format != "text" && format != "markdown" {
		return &engine.Error{Code: engine.ErrUsage, Message: "--format must be text or markdown"}
	}
	if c.g.json && format != "text" {
		return &engine.Error{Code: engine.ErrUsage, Message: "--json and --format markdown cannot be combined"}
	}
	return nil
}
