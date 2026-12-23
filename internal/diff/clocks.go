package diff

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

const StillClock = "still"

const stillClockNote = " (only when requests share the same second)"

func ClockNote(clock string) string {
	if clock == StillClock {
		return stillClockNote
	}
	return ""
}

type trait struct{ where, path, value, on, a, b string }

func (p trait) area() trait { return trait{where: withoutIDs(p.where)} }

func (p trait) place() trait { return trait{where: withoutIDs(p.where), path: p.path} }

func (p trait) spot() trait {
	return trait{where: withoutIDs(p.where), path: p.path, on: withoutIDs(withoutNumericTimes(p.on))}
}

func (p trait) exact() trait {
	return trait{where: p.where, path: p.path, value: p.value, on: p.on, a: "exact"}
}

func (p trait) withoutNumericTimes() trait {
	return trait{where: p.where, path: p.path, value: withoutNumericTimes(p.value), on: withoutNumericTimes(p.on), a: "times"}
}

func (p trait) masked() trait {
	m := p.spot()
	m.value, m.a = withoutIDs(withoutNumericTimes(p.value)), "masked"
	return m
}

func (p trait) sides() []trait {
	var out []trait
	for name, value := range map[string]string{"a": p.a, "b": p.b} {
		if value != nothing {
			out = append(out, trait{where: p.where, path: p.path, value: value, a: name})
		}
	}
	return out
}

var (
	randomID    = regexp.MustCompile(`(?i)\b(?:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9a-f]{16,})\b`)
	numericTime = regexp.MustCompile(`\b[12]\d{9}(?:\d{3})?(?:\.\d+)?\b`)
)

func withoutNumericTimes(s string) string { return numericTime.ReplaceAllString(s, "<time>") }

func withoutIDs(s string) string { return randomID.ReplaceAllString(s, "<id>") }

var nothing = timeless(nil)

var timeInText = regexp.MustCompile(`\d{4}-\d\d-\d\d[T ]\d\d:\d\d(:\d\d(\.\d+)?)?(Z|[+-]\d\d(:?\d\d)?)?|(Mon|Tue|Wed|Thu|Fri|Sat|Sun), \d\d [A-Z][a-z]{2} \d{4} \d\d:\d\d:\d\d GMT`)

func withoutTimes(v any) any {
	switch v := v.(type) {
	case string:
		if _, ok := parseTime(v); ok {
			return "<time>"
		}
		return timeInText.ReplaceAllString(v, "<time>")
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = withoutTimes(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = withoutTimes(e)
		}
		return out
	}
	return v
}

func timeless(vs ...any) string {
	var out strings.Builder
	for _, v := range vs {
		out.WriteString(canonical(withoutTimes(v)))
		out.WriteByte('\x00')
	}
	return out.String()
}

func viewTraits(v *ChangeView) (kind string, value any) {
	if v == nil {
		return "none", nil
	}
	if len(v.Columns) == 0 {
		return v.Kind, v.Row
	}
	columns := map[string]any{}
	for name, c := range v.Columns {
		columns[name] = []any{c.From, c.To}
	}
	return v.Kind, []any{v.Row, columns}
}

func fieldTrait(whole trait, f Field) trait {
	return trait{whole.where, whole.path + " " + f.Path, timeless(f.A, f.B, f.Text), whole.on, timeless(f.A), timeless(f.B)}
}

func rowTrait(d RowDiff) trait {
	aKind, a := viewTraits(d.A)
	bKind, b := viewTraits(d.B)
	values := []any{a, b}
	for _, f := range d.References {
		values = append(values, f.Path, f.A, f.B)
	}
	return trait{"database " + d.Table, aKind + ">" + bKind, timeless(values...), timeless(d.Key), timeless(a), timeless(b)}
}

func fileTrait(d FileDiff) trait {
	side := func(v *FileView) (string, any) {
		if v == nil {
			return "none", nil
		}
		return v.Change, []any{v.Symlink, v.ContentType, v.Size}
	}
	aKind, a := side(d.A)
	bKind, b := side(d.B)
	return trait{"files " + d.Path, aKind + ">" + bKind, timeless(a, b, d.Text), "", timeless(a), timeless(b)}
}

func itemTrait(section string, d ItemDiff) trait {
	m, where := itemSideMap(d), section
	switch section {
	case "emails":
		where += " " + emailIdentity(m)
	case "sms":
		where += " " + smsIdentity(m)
	}
	for _, key := range []string{"service", "kind", "host", "method", "path"} {
		where += " " + stringField(m, key)
	}
	return trait{where, d.Change, timeless(d.A, d.B), timeless(m["query"], m["request"]), timeless(d.A), timeless(d.B)}
}

func keepFields(fields []Field, whole trait, ok func(trait) bool) ([]Field, bool) {
	if len(fields) == 0 {
		return fields, ok(whole)
	}
	kept := slices.DeleteFunc(slices.Clone(fields), func(f Field) bool { return !ok(fieldTrait(whole, f)) })
	return kept, len(kept) > 0
}

func (r *Report) keep(ok func(trait) bool) *Report {
	out := *r
	items := func(section string, list []ItemDiff) []ItemDiff {
		var kept []ItemDiff
		for _, d := range list {
			fields, some := keepFields(d.Fields, itemTrait(section, d), ok)
			if d.Fields = fields; some {
				kept = append(kept, d)
			}
		}
		return kept
	}
	out.Setup, out.Database = nil, nil
	for _, d := range r.Database {
		fields, some := keepFields(d.Fields, rowTrait(d), ok)
		if d.Fields = fields; some {
			out.Database = append(out.Database, d)
		}
	}
	out.Files = slices.DeleteFunc(slices.Clone(r.Files), func(d FileDiff) bool { return !ok(fileTrait(d)) })
	out.Calls, out.Emails, out.SMS = items("calls", r.Calls), items("emails", r.Emails), items("sms", r.SMS)
	out.Responses, out.Blocked = items("responses", r.Responses), items("blocked", r.Blocked)
	out.Extra = nil
	for name, list := range r.Extra {
		if list = items(name, list); len(list) > 0 {
			if out.Extra == nil {
				out.Extra = map[string][]ItemDiff{}
			}
			out.Extra[name] = list
		}
	}
	out.finish()
	return &out
}

func traitsOf(reports []*Report, of func(trait) trait) map[trait]bool {
	out := map[trait]bool{}
	for _, r := range reports {
		r.keep(func(p trait) bool { out[of(p)] = true; return true })
	}
	return out
}

func (r *Report) Beyond(known ...*Report) *Report {
	seen, sides := map[trait]int{}, map[trait]bool{}
	for _, k := range known {
		here := map[trait]int{}
		k.keep(func(p trait) bool {
			for _, form := range []trait{p.exact(), p.withoutNumericTimes(), p.masked()} {
				here[form]++
			}
			for _, s := range p.sides() {
				sides[s] = true
			}
			return true
		})
		for p, n := range here {
			seen[p] = max(seen[p], n)
		}
	}
	left, spare := maps.Clone(seen), maps.Clone(seen)
	r.keep(func(p trait) bool {
		if e := p.exact(); left[e] > 0 {
			left[e]--
			spare[p.masked()]--
		}
		return true
	})
	left = maps.Clone(seen)
	return r.keep(func(p trait) bool {
		e, m := p.exact(), p.masked()
		if left[e] > 0 {
			left[e]--
			return false
		}
		onlyTime := seen[p.withoutNumericTimes()] > 0
		changed := seen[e] == 0 && slices.ContainsFunc(p.sides(), func(s trait) bool {
			return sides[s] && (!onlyTime || numericTime.MatchString(s.value))
		})
		if spare[m] <= 0 || changed {
			return true
		}
		spare[m]--
		return false
	})
}

func (r *Report) Unexplained(noisy []*Report, reported ...*Report) *Report {
	noise, areas, places := traitsOf(noisy, trait.area), traitsOf(reported, trait.area), traitsOf(reported, trait.place)
	return r.keep(func(p trait) bool {
		return !places[p.place()] && (areas[p.area()] || !noise[p.area()])
	})
}

func Repeated(reports []*Report, known ...*Report) *Report {
	places := traitsOf(known, trait.place)
	forms := []func(trait) trait{trait.masked, trait.spot, trait.area}
	counts := make([]map[trait]int, len(forms))
	for i, form := range forms {
		counts[i] = map[trait]int{}
		for _, r := range reports {
			for p := range traitsOf([]*Report{r}, form) {
				counts[i][p]++
			}
		}
	}
	always := func(i int, p trait) bool { return counts[i][forms[i](p)] == len(reports) }
	settled := map[trait]bool{}
	for _, r := range reports {
		r.keep(func(p trait) bool {
			if always(1, p) {
				settled[p.area()] = true
			}
			return true
		})
	}
	return reports[0].keep(func(p trait) bool {
		switch {
		case places[p.place()]:
			return always(0, p)
		case settled[p.area()]:
			return always(1, p)
		}
		return always(2, p)
	})
}

func (r *Report) Add(o *Report, clock string) {
	items := func(list []ItemDiff) []ItemDiff {
		out := slices.Clone(list)
		for i := range out {
			out[i].Clock = clock
		}
		return out
	}
	for _, d := range o.Database {
		d.Clock = clock
		r.Database = append(r.Database, d)
	}
	for _, d := range o.Files {
		d.Clock = clock
		r.Files = append(r.Files, d)
	}
	r.Calls, r.Emails, r.SMS = append(r.Calls, items(o.Calls)...), append(r.Emails, items(o.Emails)...), append(r.SMS, items(o.SMS)...)
	r.Responses, r.Blocked = append(r.Responses, items(o.Responses)...), append(r.Blocked, items(o.Blocked)...)
	for name, list := range o.Extra {
		if r.Extra == nil {
			r.Extra = map[string][]ItemDiff{}
		}
		r.Extra[name] = append(r.Extra[name], items(list)...)
	}
	r.finish()
}

func (r *Report) finish() {
	r.Equal = totalCount(r.counts()) == 0
	r.Summary = r.BuildSummary()
}
