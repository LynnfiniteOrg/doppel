package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/LynnfiniteOrg/doppel/internal/credential"
	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
)

func compact(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return credential.Cut(string(b), 160, false)
}

func findingLabel(f diff.Finding) string {
	clock, _ := f.Difference["clock"].(string)
	return findingText(f) + notSentNote(f.Difference["a"], f.Difference["b"]) + diff.ClockNote(clock)
}

func findingText(f diff.Finding) string {
	d := f.Difference
	switch f.Section {
	case "setup":
		return fmt.Sprintf("run setup of %v", d["table"])
	case "database":
		key, _ := d["key"].(map[string]any)
		label := fmt.Sprintf("%v %s", d["table"], keyText(key))
		if col, ok := d["column"].(string); ok {
			label += ", column " + col
		}
		return label
	case "scenario":
		return fmt.Sprintf("base %s, branch %s", outcomeText(d["a"]), outcomeText(d["b"]))
	case "files":
		return fmt.Sprintf("%s (base %s, branch %s)", terminalName(fmt.Sprint(d["path"])), fileChangeWord(d["a"]), fileChangeWord(d["b"]))
	}
	itemLabel := callLabel
	switch f.Section {
	case "emails":
		itemLabel = emailLabel
	case "sms":
		itemLabel = smsLabel
	case "blocked":
		itemLabel = blockedLabel
	default:
		for _, s := range diff.ExtraSections() {
			if s.Name == f.Section {
				itemLabel = sectionLabel(s)
			}
		}
	}
	label := func(v any) string {
		text := itemLabel(v)
		if m, _ := v.(map[string]any); m["kind"] == "webhook" {
			if event := diff.WebhookEvent(m["request"]); event != "" {
				text += fmt.Sprintf(" (%s)", event)
			}
		}
		return text
	}
	switch d["change"] {
	case "only_in_a":
		return "missing from branch: " + label(d["a"])
	case "only_in_b":
		return "added in branch: " + label(d["b"])
	}
	changed := "changed"
	if fields, _ := d["fields"].([]any); len(fields) == 1 {
		if field, _ := fields[0].(map[string]any); field != nil {
			changed = fmt.Sprintf("changed %v", field["path"])
		}
	}
	return changed + ": " + label(d["a"])
}

func unmetLabel(u diff.UnmetExpectation) string {
	return findingLabel(diff.Finding{Section: u.Section, Difference: u.Match})
}

func outcomeText(v any) string {
	m, _ := v.(map[string]any)
	if ok, _ := m["ok"].(bool); ok {
		return fmt.Sprintf("exit %v", m["exit_code"])
	}
	return fmt.Sprintf("exit %v (failed)", m["exit_code"])
}

func findingDetail(f diff.Finding, a, b string) []string {
	d := f.Difference
	var lines []string
	if fields, _ := d["fields"].([]any); len(fields) > 0 {
		for _, v := range fields {
			field, _ := v.(map[string]any)
			text, _ := field["text"].(string)
			lines = append(lines, fieldLines(fmt.Sprint(field["path"]), field["a"], field["b"], text)...)
		}
		return lines
	}
	sides := []struct{ name, key string }{{a, "a"}, {b, "b"}}
	switch {
	case f.Section == "database" || f.Section == "setup":
		for _, side := range sides {
			change, _ := d[side.key].(map[string]any)
			text := "no change"
			switch {
			case change == nil:
			case f.Section == "setup":
				text = compact(change)
			case d["column"] != nil:
				text = compact(change["from"]) + " -> " + compact(change["to"])
			case change["row"] != nil:
				text = fmt.Sprintf("%v %s", change["kind"], compact(change["row"]))
			default:
				text = fmt.Sprintf("%v %s", change["kind"], compact(change["columns"]))
			}
			lines = append(lines, side.name+": "+text)
		}
	case f.Section == "files":
		for _, side := range sides {
			lines = append(lines, side.name+": "+fileSideText(d[side.key]))
		}
		if text, _ := d["text"].(string); text != "" {
			lines = append(lines, strings.Split(strings.TrimSuffix(terminalText(text), "\n"), "\n")...)
		}
	case d["change"] == "only_in_a":
		lines = append(lines, a+": "+compact(d["a"]))
	case d["change"] == "only_in_b":
		lines = append(lines, b+": "+compact(d["b"]))
	}
	return lines
}

func renderDiff(w io.Writer, r *diff.Report) {
	renderDiffWithSummary(w, r, r.EffectiveSummary())
}

func renderDiffWithSummary(w io.Writer, r *diff.Report, summary *diff.Summary) {
	if e := r.Expectations; e != nil {
		fmt.Fprintf(w, "%s and %s: %d expected, %d unexpected, %d unmet expectations\n", r.A, r.B, len(e.Expected), len(e.Unexpected), len(e.Unmet))
		if len(e.Unexpected) > 0 {
			fmt.Fprintln(w, "\nunexpected")
			for _, f := range e.Unexpected {
				fmt.Fprintf(w, "  %s: %s\n", f.Section, findingLabel(f))
				for _, line := range findingDetail(f, r.A, r.B) {
					fmt.Fprintf(w, "    %s\n", line)
				}
			}
		}
		if len(e.Unmet) > 0 {
			fmt.Fprintln(w, "\nunmet expectations")
			for _, u := range e.Unmet {
				fmt.Fprintf(w, "  %s: %s: %s (%d more expected)\n    %s\n", u.Expectation, u.Section, unmetLabel(u), u.Remaining, u.Reason)
			}
		}
		if len(e.Expected) > 0 {
			fmt.Fprintln(w, "\nexpected")
			for _, f := range e.Expected {
				fmt.Fprintf(w, "  %s: %s (%s)\n", f.Section, findingLabel(f.Finding), f.Expectation)
			}
		}
		renderNotes(w, r)
		return
	}
	total := len(r.Setup) + len(r.Database) + len(r.Files) + len(r.Calls) + len(r.Emails) + len(r.SMS) + len(r.Responses) + len(r.Blocked)
	for _, items := range r.Extra {
		total += len(items)
	}
	if r.Equal {
		fmt.Fprintf(w, "%s and %s did the same thing\n", r.A, r.B)
	} else {
		places := "places"
		if total == 1 {
			places = "place"
		}
		fmt.Fprintf(w, "%s and %s differ in %d %s\n", r.A, r.B, total, places)
	}
	renderSummaryText(w, summary)
	if len(r.Setup) > 0 {
		fmt.Fprintln(w, "\nrun setup (migrations)")
		for _, d := range r.Setup {
			fmt.Fprintf(w, "  %s\n", d.Table)
			fmt.Fprintf(w, "    %s: %s\n", r.A, setupText(d.A))
			fmt.Fprintf(w, "    %s: %s\n", r.B, setupText(d.B))
		}
	}
	if len(r.Database) > 0 {
		fmt.Fprintln(w, "\ndatabase")
		for _, d := range r.Database {
			fmt.Fprintf(w, "  %s %s%s\n", d.Table, keyText(d.Key), diff.ClockNote(d.Clock))
			a, b := changeText(d.A), changeText(d.B)
			if d.A != nil && d.B != nil && d.A.Kind == d.B.Kind {
				a, b = sameKindText(d.A, d.B)
			}
			fmt.Fprintf(w, "    %s: %s\n", r.A, a)
			fmt.Fprintf(w, "    %s: %s\n", r.B, b)
			for _, f := range d.Fields {
				if f.Text != "" {
					writeFieldLines(w, fieldLines(f.Path, f.A, f.B, f.Text))
				}
			}
		}
	}
	if len(r.Files) > 0 {
		fmt.Fprintln(w, "\nfiles")
		for _, d := range r.Files {
			fmt.Fprintf(w, "  %s%s\n    %s: %s\n    %s: %s\n", terminalName(d.Path), diff.ClockNote(d.Clock), r.A, fileText(d.A), r.B, fileText(d.B))
			if d.Text != "" {
				fmt.Fprint(w, terminalText(d.Text))
			}
		}
	}
	type itemSection struct {
		name  string
		items []diff.ItemDiff
		label func(any) string
	}
	sections := []itemSection{{"calls", r.Calls, callLabel}, {"emails", r.Emails, emailLabel}, {"sms", r.SMS, smsLabel}}
	for _, s := range diff.ExtraSections() {
		sections = append(sections, itemSection{s.Name, r.Extra[s.Name], sectionLabel(s)})
	}
	sections = append(sections, itemSection{"responses", r.Responses, callLabel}, itemSection{"blocked calls to hosts doppel doesn't fake", r.Blocked, blockedLabel})
	for _, section := range sections {
		if len(section.items) == 0 {
			continue
		}
		fmt.Fprintf(w, "\n%s\n", section.name)
		for _, it := range section.items {
			switch it.Change {
			case "only_in_a":
				fmt.Fprintf(w, "  only in %s: %s%s\n", r.A, section.label(it.A)+notSentNote(it.A, it.B), diff.ClockNote(it.Clock))
			case "only_in_b":
				fmt.Fprintf(w, "  only in %s: %s%s\n", r.B, section.label(it.B)+notSentNote(it.A, it.B), diff.ClockNote(it.Clock))
			default:
				fmt.Fprintf(w, "  changed: %s%s\n", section.label(it.A)+notSentNote(it.A, it.B), diff.ClockNote(it.Clock))
				for _, f := range it.Fields {
					writeFieldLines(w, fieldLines(f.Path, f.A, f.B, f.Text))
				}
			}
		}
	}
	renderNotes(w, r)
}

func renderSummaryText(w io.Writer, s *diff.Summary) {
	if s == nil || len(s.Top) == 0 {
		return
	}
	fmt.Fprintln(w, "\nsummary")
	for _, it := range s.Top {
		prefix := ""
		if it.Scenario != "" {
			prefix = "[" + terminalName(it.Scenario) + "] "
		}
		fmt.Fprintf(w, "  %d. [%s] %s%s\n", it.Rank, terminalName(it.Priority), prefix, terminalName(it.Text))
	}
	if s.Omitted > 0 {
		fmt.Fprintf(w, "  ... and %d more grouped changes\n", s.Omitted)
	}
}

func fieldLines(path string, a, b any, text string) []string {
	if text == "" {
		return []string{fmt.Sprintf("%s: %s -> %s", terminalName(path), compact(a), compact(b))}
	}
	return append([]string{terminalName(path) + ":"}, strings.Split(strings.TrimSuffix(terminalText(text), "\n"), "\n")...)
}

func writeFieldLines(w io.Writer, lines []string) {
	fmt.Fprintf(w, "    %s\n", lines[0])
	for _, line := range lines[1:] {
		fmt.Fprintln(w, line)
	}
}

func renderNotes(w io.Writer, r *diff.Report) {
	if len(r.Noise) > 0 {
		fmt.Fprintf(w, "\nignored as noise (differs between %s and control %s):\n  %s\n", r.A, r.Control, strings.Join(r.Noise, "\n  "))
	}
	for _, note := range r.Notes {
		fmt.Fprintf(w, "\nnote: %s\n", note)
	}
	for _, warning := range r.Warnings {
		fmt.Fprintf(w, "\nwarning: %s\n", warning)
	}
}

func terminalText(s string) string { return escapeControls(s, true) }

func terminalName(s string) string { return escapeControls(s, false) }

func escapeControls(s string, keepLines bool) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, "\\x%02x", s[0])
		case keepLines && (r == '\n' || r == '\t'):
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, "\\x%02x", r)
		case r >= 0x80 && r < 0xa0:
			fmt.Fprintf(&b, "\\u%04x", r)
		default:
			b.WriteString(s[:size])
		}
		s = s[size:]
	}
	return b.String()
}

func fileChangeWord(v any) string {
	if m, _ := v.(map[string]any); m != nil {
		return fmt.Sprint(m["change"])
	}
	return "unchanged"
}

func fileSideText(v any) string {
	m, _ := v.(map[string]any)
	if m == nil {
		return fileText(nil)
	}
	n, _ := m["size"].(json.Number)
	size, _ := n.Int64()
	link, _ := m["symlink"].(string)
	contentType, _ := m["content_type"].(string)
	etag, _ := m["etag"].(string)
	checksum, _ := m["checksum"].(string)
	var metadata map[string]string
	if meta, ok := m["metadata"].(map[string]any); ok {
		metadata = map[string]string{}
		for k, v := range meta {
			metadata[k] = fmt.Sprint(v)
		}
	}
	return fileText(&diff.FileView{Change: fmt.Sprint(m["change"]), Size: size, SHA256: fmt.Sprint(m["sha256"]), Symlink: link, ContentType: contentType, ETag: etag, Checksum: checksum, Metadata: metadata})
}

func fileText(f *diff.FileView) string {
	if f == nil {
		return "no change"
	}
	text := fmt.Sprintf("%s, %d bytes, sha256 %s", f.Change, f.Size, f.SHA256)
	if f.Symlink != "" {
		text += " -> " + terminalName(f.Symlink)
	}
	if f.ContentType != "" {
		text += ", " + terminalName(f.ContentType)
	}
	if f.ETag != "" {
		text += ", etag " + terminalName(f.ETag)
	}
	if f.Checksum != "" {
		text += ", checksum " + terminalName(f.Checksum)
	}
	for _, k := range slices.Sorted(maps.Keys(f.Metadata)) {
		text += ", metadata " + terminalName(k) + "=" + terminalName(f.Metadata[k])
	}
	return text
}

func setupText(s *diff.SetupSummary) string {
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
		parts = append(parts, "added columns "+strings.Join(s.ColumnsAdded, ", "))
	}
	if len(s.ColumnsRemoved) > 0 {
		parts = append(parts, "removed columns "+strings.Join(s.ColumnsRemoved, ", "))
	}
	for _, n := range []struct {
		count int
		verb  string
	}{{s.Inserted, "inserted"}, {s.Updated, "updated"}, {s.Deleted, "deleted"}} {
		if n.count > 0 {
			parts = append(parts, fmt.Sprintf("%s %d rows", n.verb, n.count))
		}
	}
	return strings.Join(parts, "; ")
}

func keyText(key map[string]any) string {
	if len(key) == 0 {
		return "(row without a stable key)"
	}
	cols := make([]string, 0, len(key))
	for k := range key {
		cols = append(cols, k)
	}
	sort.Strings(cols)
	parts := make([]string, len(cols))
	for i, k := range cols {
		parts[i] = k + "=" + compact(key[k])
	}
	return strings.Join(parts, " ")
}

func changeText(c *diff.ChangeView) string {
	if c == nil {
		return "no change"
	}
	if c.Kind != "update" {
		return c.Kind + " " + compact(c.Row)
	}
	if c.Row != nil {
		return "update " + compact(c.Row)
	}
	cols := make([]string, 0, len(c.Columns))
	for k := range c.Columns {
		cols = append(cols, k)
	}
	sort.Strings(cols)
	parts := make([]string, len(cols))
	for i, k := range cols {
		parts[i] = fmt.Sprintf("%s %s -> %s", k, compact(c.Columns[k].From), compact(c.Columns[k].To))
	}
	return "update " + strings.Join(parts, ", ")
}

func sameKindText(a, b *diff.ChangeView) (string, string) {
	if a.Kind == "update" && (a.Row == nil || b.Row == nil) {
		cols := map[string]bool{}
		for k := range a.Columns {
			cols[k] = true
		}
		for k := range b.Columns {
			cols[k] = true
		}
		var pa, pb []string
		for _, k := range sortedNames(cols) {
			ca, oka := a.Columns[k]
			cb, okb := b.Columns[k]
			if oka == okb && sameJSON(ca, cb) {
				continue
			}
			pa = append(pa, columnText(k, ca, oka))
			pb = append(pb, columnText(k, cb, okb))
		}
		return "update " + strings.Join(pa, ", "), "update " + strings.Join(pb, ", ")
	}
	cols := map[string]bool{}
	for k := range a.Row {
		cols[k] = true
	}
	for k := range b.Row {
		cols[k] = true
	}
	var pa, pb []string
	for _, k := range sortedNames(cols) {
		if !sameJSON(a.Row[k], b.Row[k]) {
			pa = append(pa, k+"="+compact(a.Row[k]))
			pb = append(pb, k+"="+compact(b.Row[k]))
		}
	}
	return a.Kind + " with " + strings.Join(pa, ", "), b.Kind + " with " + strings.Join(pb, ", ")
}

func sameJSON(a, b any) bool {
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errX == nil && errY == nil && string(x) == string(y)
}

func columnText(col string, c diff.FromTo, changed bool) string {
	if !changed {
		return col + " unchanged"
	}
	return fmt.Sprintf("%s %s -> %s", col, compact(c.From), compact(c.To))
}

func sortedNames(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func callLabel(v any) string {
	m, _ := v.(map[string]any)
	label := fmt.Sprintf("%v %v", m["method"], m["path"])
	if status, ok := m["status"]; ok {
		label += fmt.Sprintf(" -> %v", status)
	}
	if s, ok := m["service"]; ok {
		label = fmt.Sprintf("%v %v: %s", s, m["kind"], label)
	}
	return label
}

func blockedLabel(v any) string {
	m, _ := v.(map[string]any)
	if m["method"] == "CONNECT" {
		return fmt.Sprintf("CONNECT %v", m["host"])
	}
	path, _ := m["path"].(string)
	return fmt.Sprintf("%v http://%v%s", m["method"], m["host"], path)
}

func smsLabel(v any) string {
	m, _ := v.(map[string]any)
	return fmt.Sprintf("to %s: %s", compact(m["To"]), compact(m["Body"]))
}

func sectionLabel(s fake.Section) func(any) string {
	return func(v any) string {
		m, _ := v.(map[string]any)
		parts := make([]string, len(s.Label))
		for i, k := range s.Label {
			parts[i] = compact(m[k])
		}
		return strings.Join(parts, ": ")
	}
}

func emailLabel(v any) string {
	m, _ := v.(map[string]any)
	return fmt.Sprintf("to %s: %s", compact(m["to"]), compact(m["subject"]))
}

func notSentNote(a, b any) string { return terminalName(diff.NotSentNote(a, b)) }
