package diff

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
)

const SummaryMaxItems = 10

type Summary struct {
	Total   int           `json:"total"`
	Counts  SummaryCounts `json:"counts"`
	Top     []SummaryItem `json:"top"`
	Omitted int           `json:"omitted,omitempty"`
}

type SummaryCounts struct {
	Scenario  int            `json:"scenario,omitempty"`
	Setup     int            `json:"setup,omitempty"`
	Database  int            `json:"database,omitempty"`
	Files     int            `json:"files,omitempty"`
	Calls     int            `json:"calls,omitempty"`
	Emails    int            `json:"emails,omitempty"`
	SMS       int            `json:"sms,omitempty"`
	Responses int            `json:"responses,omitempty"`
	Blocked   int            `json:"blocked,omitempty"`
	Extra     map[string]int `json:"extra,omitempty"`
}

type SummaryItem struct {
	Rank     int    `json:"rank"`
	Priority string `json:"priority"`
	Section  string `json:"section"`
	Kind     string `json:"kind"`
	Target   string `json:"target"`
	Count    int    `json:"count"`
	Text     string `json:"text"`
	Scenario string `json:"scenario,omitempty"`
	Clock    string `json:"clock,omitempty"`
}

type ScenarioSummaryInput struct {
	Name         string
	Report       *Report
	Outcome      *Finding
	StillOutcome *Finding
	ErrorCode    string
}

func (r *Report) EffectiveSummary() *Summary {
	if r == nil {
		return nil
	}
	if r.Summary != nil {
		return r.Summary
	}
	return r.BuildSummary()
}

func (r *Report) BuildSummary() *Summary {
	if r == nil {
		return nil
	}
	return summarizeItems(r.counts(), r.summaryItems(""))
}

func SummarizeScenario(name string, r *Report, outcome *Finding, errCode string, still ...*Finding) *Summary {
	if r == nil && outcome == nil && errCode == "" {
		return nil
	}
	var counts SummaryCounts
	if r != nil {
		counts = r.counts()
	}
	items := scenarioSummaryItems("", name, r, append([]*Finding{outcome}, still...), errCode, &counts)
	return summarizeItems(counts, items)
}

func SummarizeCheck(scenarios []ScenarioSummaryInput) *Summary {
	if len(scenarios) == 0 {
		return nil
	}
	var counts SummaryCounts
	var items []SummaryItem
	includeScenario := len(scenarios) > 1
	any := false
	for _, sc := range scenarios {
		if sc.Report == nil && sc.Outcome == nil && sc.StillOutcome == nil && sc.ErrorCode == "" {
			continue
		}
		any = true
		var scCounts SummaryCounts
		if sc.Report != nil {
			scCounts = sc.Report.counts()
			addCounts(&counts, scCounts)
		}
		tag := ""
		if includeScenario {
			tag = sc.Name
		}
		var scenarioOnlyCounts SummaryCounts
		scItems := scenarioSummaryItems(tag, sc.Name, sc.Report, []*Finding{sc.Outcome, sc.StillOutcome}, sc.ErrorCode, &scenarioOnlyCounts)
		counts.Scenario += scenarioOnlyCounts.Scenario
		items = append(items, scItems...)
	}
	if !any {
		return nil
	}
	return summarizeItems(counts, items)
}

func scenarioSummaryItems(tag, name string, r *Report, outcomes []*Finding, errCode string, counts *SummaryCounts) []SummaryItem {
	var items []SummaryItem
	target := name
	if target == "" {
		target = "scenario"
	}
	if errCode != "" {
		counts.Scenario++
		items = append(items, SummaryItem{
			Priority: "critical",
			Section:  "scenario",
			Kind:     "failed",
			Target:   target,
			Count:    1,
			Text:     "scenario failed: " + errCode,
			Scenario: tag,
		})
	}
	for _, outcome := range outcomes {
		if outcome == nil {
			continue
		}
		counts.Scenario++
		aSide, _ := outcome.Difference["a"].(map[string]any)
		bSide, _ := outcome.Difference["b"].(map[string]any)
		aExit := fmt.Sprint(aSide["exit_code"])
		bExit := fmt.Sprint(bSide["exit_code"])
		kind := "exit_changed"
		text := fmt.Sprintf("scenario exited %v instead of %v", bExit, aExit)
		if aSide["exit_code"] != nil && bSide["exit_code"] != nil && aExit == bExit {
			kind = "outcome_changed"
			text = fmt.Sprintf("scenario outcome changed (ok %v -> %v, exit %v)", aSide["ok"], bSide["ok"], bExit)
		}
		clock, _ := outcome.Difference["clock"].(string)
		items = append(items, SummaryItem{
			Priority: "critical",
			Section:  "scenario",
			Kind:     kind,
			Target:   target,
			Count:    1,
			Text:     text + ClockNote(clock),
			Scenario: tag,
			Clock:    clock,
		})
	}
	if r != nil {
		items = append(items, r.summaryItems(tag)...)
	}
	return items
}

func (r *Report) counts() SummaryCounts {
	c := SummaryCounts{
		Setup:     len(r.Setup),
		Database:  len(r.Database),
		Files:     len(r.Files),
		Calls:     len(r.Calls),
		Emails:    len(r.Emails),
		SMS:       len(r.SMS),
		Responses: len(r.Responses),
		Blocked:   len(r.Blocked),
	}
	for name, items := range r.Extra {
		if len(items) > 0 {
			if c.Extra == nil {
				c.Extra = map[string]int{}
			}
			c.Extra[name] = len(items)
		}
	}
	return c
}

func addCounts(dst *SummaryCounts, src SummaryCounts) {
	dst.Scenario += src.Scenario
	dst.Setup += src.Setup
	dst.Database += src.Database
	dst.Files += src.Files
	dst.Calls += src.Calls
	dst.Emails += src.Emails
	dst.SMS += src.SMS
	dst.Responses += src.Responses
	dst.Blocked += src.Blocked
	for k, v := range src.Extra {
		if v > 0 {
			if dst.Extra == nil {
				dst.Extra = map[string]int{}
			}
			dst.Extra[k] += v
		}
	}
}

func totalCount(c SummaryCounts) int {
	total := c.Scenario + c.Setup + c.Database + c.Files + c.Calls + c.Emails + c.SMS + c.Responses + c.Blocked
	for _, v := range c.Extra {
		total += v
	}
	return total
}

func summarizeItems(counts SummaryCounts, items []SummaryItem) *Summary {
	sort.Slice(items, func(i, j int) bool {
		return compareSummaryItems(items[i], items[j]) < 0
	})
	omitted := 0
	if len(items) > SummaryMaxItems {
		omitted = len(items) - SummaryMaxItems
		items = items[:SummaryMaxItems]
	}
	top := make([]SummaryItem, len(items))
	for i, it := range items {
		it.Rank = i + 1
		top[i] = it
	}
	return &Summary{
		Total:   totalCount(counts),
		Counts:  counts,
		Top:     top,
		Omitted: omitted,
	}
}

func compareSummaryItems(a, b SummaryItem) int {
	return cmp.Or(
		cmp.Compare(priorityOrder(a.Priority), priorityOrder(b.Priority)),
		cmp.Compare(b.Count, a.Count),
		cmp.Compare(sectionOrder(a.Section), sectionOrder(b.Section)),
		cmp.Compare(a.Section, b.Section),
		cmp.Compare(kindOrder(a.Kind), kindOrder(b.Kind)),
		cmp.Compare(a.Target, b.Target),
		cmp.Compare(a.Scenario, b.Scenario),
		cmp.Compare(a.Text, b.Text),
	)
}

func priorityOrder(p string) int {
	switch p {
	case "critical":
		return 0
	case "high":
		return 1
	case "medium":
		return 2
	default:
		return 3
	}
}

func sectionOrder(s string) int {
	switch s {
	case "scenario":
		return 0
	case "blocked":
		return 1
	case "setup":
		return 2
	case "calls":
		return 3
	case "emails":
		return 4
	case "sms":
		return 5
	case "responses":
		return 7
	case "database":
		return 8
	case "files":
		return 9
	default:
		return 6
	}
}

func kindOrder(k string) int {
	switch k {
	case "failed":
		return 0
	case "exit_changed":
		return 1
	case "status_changed":
		return 2
	case "missing":
		return 3
	case "added":
		return 4
	case "migration":
		return 5
	case "rows_differ":
		return 6
	case "changed":
		return 7
	default:
		return 8
	}
}

func (r *Report) summaryItems(scenario string) []SummaryItem {
	still := func(clock string) bool { return clock == StillClock }
	only := func(list []ItemDiff, want bool) []ItemDiff {
		return slices.DeleteFunc(slices.Clone(list), func(d ItemDiff) bool { return still(d.Clock) != want })
	}
	part := func(want bool) *Report {
		out := &Report{Calls: only(r.Calls, want), Emails: only(r.Emails, want), SMS: only(r.SMS, want), Responses: only(r.Responses, want), Blocked: only(r.Blocked, want), Extra: map[string][]ItemDiff{}}
		out.Database = slices.DeleteFunc(slices.Clone(r.Database), func(d RowDiff) bool { return still(d.Clock) != want })
		out.Files = slices.DeleteFunc(slices.Clone(r.Files), func(d FileDiff) bool { return still(d.Clock) != want })
		for name, list := range r.Extra {
			out.Extra[name] = only(list, want)
		}
		return out
	}
	stills := part(true)
	if totalCount(stills.counts()) == 0 {
		return r.clockItems(scenario)
	}
	moving := part(false)
	moving.Setup = r.Setup
	items := stills.clockItems(scenario)
	for i := range items {
		items[i].Clock = StillClock
		items[i].Text += stillClockNote
	}
	return append(moving.clockItems(scenario), items...)
}

func (r *Report) clockItems(scenario string) []SummaryItem {
	var items []SummaryItem
	items = append(items, summarizeBlocked(r.Blocked, scenario)...)
	items = append(items, summarizeSetup(r.Setup, scenario)...)
	items = append(items, summarizeCalls(r.Calls, scenario)...)
	items = append(items, summarizeEmails(r.Emails, scenario)...)
	items = append(items, summarizeSMS(r.SMS, scenario)...)
	for _, s := range ExtraSections() {
		if len(r.Extra[s.Name]) > 0 {
			items = append(items, summarizeExtra(s.Name, s.Label, r.Extra[s.Name], scenario)...)
		}
	}
	items = append(items, summarizeResponses(r.Responses, scenario)...)
	items = append(items, summarizeDatabase(r.Database, scenario)...)
	items = append(items, summarizeFiles(r.Files, scenario)...)
	return items
}

type summaryGroup struct {
	priority string
	section  string
	kind     string
	target   string
	count    int
	fields   []string
	seenFld  map[string]bool
	extra    string
}

func addGroupField(g *summaryGroup, path string) {
	if path == "" {
		return
	}
	if g.seenFld == nil {
		g.seenFld = map[string]bool{}
	}
	if !g.seenFld[path] {
		g.seenFld[path] = true
		g.fields = append(g.fields, path)
	}
}

func itemSideMap(it ItemDiff) map[string]any {
	if it.Change == "only_in_b" {
		m, _ := it.B.(map[string]any)
		return m
	}
	m, _ := it.A.(map[string]any)
	if m == nil {
		m, _ = it.B.(map[string]any)
	}
	return m
}

func itemKind(change string) string {
	switch change {
	case "only_in_a":
		return "missing"
	case "only_in_b":
		return "added"
	default:
		return "changed"
	}
}

func itemPriority(kind string) string {
	if kind == "changed" {
		return "medium"
	}
	return "high"
}

func formatFieldsSuffix(fields []string) string {
	if len(fields) == 0 {
		return ""
	}
	sorted := slices.Clone(fields)
	sort.Strings(sorted)
	if len(sorted) <= 2 {
		return " (" + strings.Join(sorted, ", ") + ")"
	}
	return fmt.Sprintf(" (%s, %s, +%d more)", sorted[0], sorted[1], len(sorted)-2)
}

func summarizeBlocked(blocked []ItemDiff, scenario string) []SummaryItem {
	if len(blocked) == 0 {
		return nil
	}
	groups := map[string]*summaryGroup{}
	for _, it := range blocked {
		m := itemSideMap(it)
		method := stringField(m, "method")
		host := stringField(m, "host")
		kind := itemKind(it.Change)
		target := strings.TrimSpace(method + " " + host)
		if target == "" {
			target = "(unknown host)"
		}
		key := kind + "\x00" + target
		g := groups[key]
		if g == nil {
			g = &summaryGroup{priority: "critical", section: "blocked", kind: kind, target: target}
			groups[key] = g
		}
		g.count++
	}
	var out []SummaryItem
	for _, k := range sortedKeys(groups) {
		g := groups[k]
		text := fmt.Sprintf("%s blocked call: %s", g.kind, g.target)
		if g.count > 1 {
			text = fmt.Sprintf("%d %s blocked calls: %s", g.count, g.kind, g.target)
		}
		out = append(out, SummaryItem{Priority: g.priority, Section: g.section, Kind: g.kind, Target: g.target, Count: g.count, Text: text, Scenario: scenario})
	}
	return out
}

func summarizeSetup(setup []SetupDiff, scenario string) []SummaryItem {
	out := make([]SummaryItem, 0, len(setup))
	for _, d := range setup {
		var text string
		switch {
		case d.A == nil && d.B != nil:
			text = fmt.Sprintf("branch migration on %s (%s)", d.Table, compactSetupSummary(d.B))
		case d.B == nil && d.A != nil:
			text = fmt.Sprintf("missing migration on %s (%s)", d.Table, compactSetupSummary(d.A))
		default:
			text = fmt.Sprintf("migration on %s differs (branch: %s)", d.Table, compactSetupSummary(d.B))
		}
		out = append(out, SummaryItem{
			Priority: "high",
			Section:  "setup",
			Kind:     "migration",
			Target:   d.Table,
			Count:    1,
			Text:     text,
			Scenario: scenario,
		})
	}
	return out
}

func compactSetupSummary(s *SetupSummary) string {
	if s == nil {
		return "no change"
	}
	var parts []string
	if s.TableAdded {
		parts = append(parts, "table added")
	}
	if s.TableRemoved {
		parts = append(parts, "table removed")
	}
	if len(s.ColumnsAdded) > 0 {
		parts = append(parts, fmt.Sprintf("+%d cols", len(s.ColumnsAdded)))
	}
	if len(s.ColumnsRemoved) > 0 {
		parts = append(parts, fmt.Sprintf("-%d cols", len(s.ColumnsRemoved)))
	}
	if s.Inserted > 0 {
		parts = append(parts, fmt.Sprintf("+%d rows", s.Inserted))
	}
	if s.Updated > 0 {
		parts = append(parts, fmt.Sprintf("~%d rows", s.Updated))
	}
	if s.Deleted > 0 {
		parts = append(parts, fmt.Sprintf("-%d rows", s.Deleted))
	}
	if len(parts) == 0 {
		return "no change"
	}
	return strings.Join(parts, ", ")
}

func summarizeCalls(calls []ItemDiff, scenario string) []SummaryItem {
	if len(calls) == 0 {
		return nil
	}
	groups := map[string]*summaryGroup{}
	for _, it := range calls {
		m := itemSideMap(it)
		service := stringField(m, "service")
		reqKind := stringField(m, "kind")
		method := stringField(m, "method")
		path := stringField(m, "path")
		event := ""
		if reqKind == "webhook" {
			event = WebhookEvent(m["request"])
		}
		kind := itemKind(it.Change)
		prefix := strings.TrimSpace(service + " " + reqKind)
		target := strings.TrimSpace(method + " " + path)
		if prefix != "" {
			target = prefix + ": " + target
		}
		if event != "" {
			target += " (" + event + ")"
		}
		key := kind + "\x00" + target
		g := groups[key]
		if g == nil {
			g = &summaryGroup{priority: itemPriority(kind), section: "calls", kind: kind, target: target}
			groups[key] = g
		}
		g.count++
		for _, f := range it.Fields {
			addGroupField(g, f.Path)
		}
	}
	var out []SummaryItem
	for _, k := range sortedKeys(groups) {
		g := groups[k]
		var text string
		if g.count == 1 {
			text = fmt.Sprintf("%s %s", g.kind, g.target)
		} else {
			text = fmt.Sprintf("%d %s calls: %s", g.count, g.kind, g.target)
		}
		if g.kind == "changed" {
			text += formatFieldsSuffix(g.fields)
		}
		out = append(out, SummaryItem{Priority: g.priority, Section: g.section, Kind: g.kind, Target: g.target, Count: g.count, Text: text, Scenario: scenario})
	}
	return out
}

func summarizeEmails(emails []ItemDiff, scenario string) []SummaryItem {
	if len(emails) == 0 {
		return nil
	}
	groups := map[string]*summaryGroup{}
	for _, it := range emails {
		m := itemSideMap(it)
		subject := stringField(m, "subject")
		notSent := NotSentNote(it.A, it.B)
		to := formatRecipients(m["to"]) + notSent
		toKey := recipientsKey(m["to"]) + notSent
		kind := itemKind(it.Change)
		target := subject
		if target == "" {
			target = to
		}
		if target == "" {
			target = "(no subject)"
		}
		key := kind + "\x00" + subject + "\x00" + toKey
		g := groups[key]
		if g == nil {
			g = &summaryGroup{priority: itemPriority(kind), section: "emails", kind: kind, target: target, extra: to}
			groups[key] = g
		}
		g.count++
		for _, f := range it.Fields {
			addGroupField(g, f.Path)
		}
	}
	var out []SummaryItem
	for _, k := range sortedKeys(groups) {
		g := groups[k]
		dest := ""
		if g.extra != "" && g.extra != g.target {
			dest = " to " + g.extra
		}
		var text string
		switch {
		case g.count == 1 && g.kind == "changed":
			text = fmt.Sprintf("changed email: %q%s%s", g.target, dest, formatFieldsSuffix(g.fields))
		case g.count == 1:
			text = fmt.Sprintf("%s email: %q%s", g.kind, g.target, dest)
		case g.kind == "changed":
			text = fmt.Sprintf("%d changed emails: %q%s%s", g.count, g.target, dest, formatFieldsSuffix(g.fields))
		default:
			text = fmt.Sprintf("%d %s emails: %q%s", g.count, g.kind, g.target, dest)
		}
		out = append(out, SummaryItem{Priority: g.priority, Section: g.section, Kind: g.kind, Target: g.target, Count: g.count, Text: text, Scenario: scenario})
	}
	return out
}

func recipientsKey(v any) string {
	switch list := v.(type) {
	case []string:
		return strings.Join(list, "\x01")
	case []any:
		parts := make([]string, len(list))
		for i, item := range list {
			parts[i] = fmt.Sprint(item)
		}
		return strings.Join(parts, "\x01")
	}
	return ""
}

func NotSentNote(a, b any) string {
	m, _ := b.(map[string]any)
	if m == nil {
		m, _ = a.(map[string]any)
	}
	if to := formatRecipients(m["not_sent_to"]); to != "" {
		return " (not sent to " + to + ")"
	}
	return ""
}

func formatRecipients(v any) string {
	switch list := v.(type) {
	case []string:
		if len(list) == 0 {
			return ""
		}
		if len(list) == 1 {
			return list[0]
		}
		return fmt.Sprintf("%s (+%d)", list[0], len(list)-1)
	case []any:
		if len(list) == 0 {
			return ""
		}
		if len(list) == 1 {
			return fmt.Sprint(list[0])
		}
		return fmt.Sprintf("%v (+%d)", list[0], len(list)-1)
	}
	return ""
}

func summarizeSMS(sms []ItemDiff, scenario string) []SummaryItem {
	if len(sms) == 0 {
		return nil
	}
	groups := map[string]*summaryGroup{}
	for _, it := range sms {
		m := itemSideMap(it)
		to := stringField(m, "To")
		if to == "" {
			to = "(unknown recipient)"
		}
		kind := itemKind(it.Change)
		key := kind + "\x00" + to
		g := groups[key]
		if g == nil {
			g = &summaryGroup{priority: itemPriority(kind), section: "sms", kind: kind, target: to}
			groups[key] = g
		}
		g.count++
		for _, f := range it.Fields {
			addGroupField(g, f.Path)
		}
	}
	var out []SummaryItem
	for _, k := range sortedKeys(groups) {
		g := groups[k]
		var text string
		if g.count == 1 {
			text = fmt.Sprintf("%s sms to %s", g.kind, g.target)
		} else {
			text = fmt.Sprintf("%d %s sms to %s", g.count, g.kind, g.target)
		}
		if g.kind == "changed" {
			text += formatFieldsSuffix(g.fields)
		}
		out = append(out, SummaryItem{Priority: g.priority, Section: g.section, Kind: g.kind, Target: g.target, Count: g.count, Text: text, Scenario: scenario})
	}
	return out
}

func summarizeExtra(section string, labelFields []string, items []ItemDiff, scenario string) []SummaryItem {
	if len(items) == 0 {
		return nil
	}
	groups := map[string]*summaryGroup{}
	for _, it := range items {
		m := itemSideMap(it)
		parts := make([]string, 0, len(labelFields))
		keyParts := make([]string, 0, len(labelFields))
		for _, lf := range labelFields {
			if v, ok := m[lf]; ok && v != nil {
				parts = append(parts, compactSummaryValue(v))
				keyParts = append(keyParts, fullSummaryValue(v))
			} else {
				keyParts = append(keyParts, "")
			}
		}
		target := strings.Join(parts, ": ")
		if target == "" {
			target = section
		}
		kind := itemKind(it.Change)
		key := kind + "\x00" + strings.Join(keyParts, "\x01")
		g := groups[key]
		if g == nil {
			g = &summaryGroup{priority: itemPriority(kind), section: section, kind: kind, target: target}
			groups[key] = g
		}
		g.count++
		for _, f := range it.Fields {
			addGroupField(g, f.Path)
		}
	}
	var out []SummaryItem
	for _, k := range sortedKeys(groups) {
		g := groups[k]
		var text string
		if g.count == 1 {
			text = fmt.Sprintf("%s %s: %s", g.kind, section, g.target)
		} else {
			text = fmt.Sprintf("%d %s %s: %s", g.count, g.kind, section, g.target)
		}
		if g.kind == "changed" {
			text += formatFieldsSuffix(g.fields)
		}
		out = append(out, SummaryItem{Priority: g.priority, Section: g.section, Kind: g.kind, Target: g.target, Count: g.count, Text: text, Scenario: scenario})
	}
	return out
}

func summarizeResponses(responses []ItemDiff, scenario string) []SummaryItem {
	if len(responses) == 0 {
		return nil
	}
	groups := map[string]*summaryGroup{}
	for _, it := range responses {
		m := itemSideMap(it)
		method := stringField(m, "method")
		path := stringField(m, "path")
		target := strings.TrimSpace(method + " " + path)
		kind := itemKind(it.Change)
		priority := itemPriority(kind)
		statusDesc := ""
		if it.Change == "changed" {
			for _, f := range it.Fields {
				if f.Path == "status" {
					kind = "status_changed"
					priority = "critical"
					statusDesc = fmt.Sprintf("status %v -> %v", f.A, f.B)
					break
				}
			}
		}
		key := kind + "\x00" + target + "\x00" + statusDesc
		g := groups[key]
		if g == nil {
			g = &summaryGroup{priority: priority, section: "responses", kind: kind, target: target, extra: statusDesc}
			groups[key] = g
		}
		g.count++
		for _, f := range it.Fields {
			if f.Path != "status" {
				addGroupField(g, f.Path)
			}
		}
	}
	var out []SummaryItem
	for _, k := range sortedKeys(groups) {
		g := groups[k]
		var text string
		switch {
		case g.kind == "status_changed" && g.count == 1:
			text = fmt.Sprintf("changed response: %s (%s)", g.target, g.extra)
		case g.kind == "status_changed":
			text = fmt.Sprintf("%d changed responses: %s (%s)", g.count, g.target, g.extra)
		case g.count == 1 && g.kind == "changed":
			text = fmt.Sprintf("changed response: %s%s", g.target, formatFieldsSuffix(g.fields))
		case g.count == 1:
			text = fmt.Sprintf("%s response: %s", g.kind, g.target)
		case g.kind == "changed":
			text = fmt.Sprintf("%d changed responses: %s%s", g.count, g.target, formatFieldsSuffix(g.fields))
		default:
			text = fmt.Sprintf("%d %s responses: %s", g.count, g.kind, g.target)
		}
		out = append(out, SummaryItem{Priority: g.priority, Section: g.section, Kind: g.kind, Target: g.target, Count: g.count, Text: text, Scenario: scenario})
	}
	return out
}

func summarizeDatabase(rows []RowDiff, scenario string) []SummaryItem {
	if len(rows) == 0 {
		return nil
	}
	type tableStats struct {
		count   int
		inserts int
		updates int
		deletes int
		refs    int
		cols    map[string]bool
	}
	byTable := map[string]*tableStats{}
	for i := range rows {
		row := &rows[i]
		st := byTable[row.Table]
		if st == nil {
			st = &tableStats{}
			byTable[row.Table] = st
		}
		st.count++
		if len(row.References) > 0 {
			st.refs++
		}
		side := row.B
		if side == nil {
			side = row.A
		}
		if side != nil {
			switch side.Kind {
			case "insert":
				st.inserts++
			case "update":
				st.updates++
			case "delete":
				st.deletes++
			}
		}
		for _, f := range row.Fields {
			if rest, ok := strings.CutPrefix(f.Path, "after."); ok {
				col := rest
				if idx := strings.IndexAny(rest, ".["); idx >= 0 {
					col = rest[:idx]
				}
				if col != "" {
					if st.cols == nil {
						st.cols = map[string]bool{}
					}
					st.cols[col] = true
				}
			}
		}
		if row.A == nil || row.B == nil || len(row.Fields) == 0 {
			if row.A != nil {
				for col := range row.A.Columns {
					if st.cols == nil {
						st.cols = map[string]bool{}
					}
					st.cols[col] = true
				}
			}
			if row.B != nil {
				for col := range row.B.Columns {
					if st.cols == nil {
						st.cols = map[string]bool{}
					}
					st.cols[col] = true
				}
			}
		}
	}
	out := make([]SummaryItem, 0, len(byTable))
	for _, table := range sortedKeys(byTable) {
		st := byTable[table]
		noun := "rows"
		verb := "differ"
		if st.count == 1 {
			noun = "row"
			verb = "differs"
		}
		detail := ""
		switch {
		case st.inserts == 0 && st.deletes == 0 && st.refs == 0 && st.updates == st.count && len(st.cols) > 0:
			colNames := slices.Sorted(maps.Keys(st.cols))
			if len(colNames) <= 3 {
				detail = strings.Join(colNames, ", ")
			} else {
				detail = fmt.Sprintf("%s, %s, +%d cols", colNames[0], colNames[1], len(colNames)-2)
			}
		default:
			var parts []string
			for _, p := range []struct {
				n      int
				single string
				plural string
			}{
				{st.updates, "update", "updates"},
				{st.inserts, "insert", "inserts"},
				{st.deletes, "delete", "deletes"},
				{st.refs, "ref mismatch", "ref mismatches"},
			} {
				if p.n > 0 {
					w := p.single
					if p.n != 1 {
						w = p.plural
					}
					parts = append(parts, fmt.Sprintf("%d %s", p.n, w))
				}
			}
			detail = strings.Join(parts, ", ")
		}
		text := fmt.Sprintf("%d %s in %s %s", st.count, noun, table, verb)
		if detail != "" {
			text += " (" + detail + ")"
		}
		out = append(out, SummaryItem{
			Priority: "medium",
			Section:  "database",
			Kind:     "rows_differ",
			Target:   table,
			Count:    st.count,
			Text:     text,
			Scenario: scenario,
		})
	}
	return out
}

func summarizeFiles(files []FileDiff, scenario string) []SummaryItem {
	out := make([]SummaryItem, 0, len(files))
	for _, f := range files {
		var kind, priority, text string
		switch {
		case f.A == nil && f.B != nil:
			switch f.B.Change {
			case "removed":
				kind, priority, text = "missing", "high", "removed file: "+f.Path
			case "added":
				kind, priority, text = "added", "high", "added file: "+f.Path
			default:
				kind, priority, text = "changed", "medium", "branch changed file: "+f.Path
			}
		case f.A != nil && f.B == nil:
			switch f.A.Change {
			case "removed":
				kind, priority, text = "added", "high", "kept file: "+f.Path
			case "added":
				kind, priority, text = "missing", "high", "missing file: "+f.Path
			default:
				kind, priority, text = "changed", "medium", "branch did not change file: "+f.Path
			}
		default:
			kind, priority, text = "changed", "medium", "changed file: "+f.Path
		}
		out = append(out, SummaryItem{
			Priority: priority,
			Section:  "files",
			Kind:     kind,
			Target:   f.Path,
			Count:    1,
			Text:     text,
			Scenario: scenario,
		})
	}
	return out
}

func stringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

func fullSummaryValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func compactSummaryValue(v any) string {
	return truncateRunes(fullSummaryValue(v), 48)
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-3]) + "..."
}
