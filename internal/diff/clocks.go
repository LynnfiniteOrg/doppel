package diff

import (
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

type trait struct{ where, path, value, on string }

func (p trait) place() trait { return trait{where: p.where, path: p.path} }

func (p trait) area() trait { return trait{where: p.where} }

var timeInText = regexp.MustCompile(`\d{4}-\d\d-\d\d[T ]\d\d:\d\d(:\d\d(\.\d+)?)?(Z|[+-]\d\d(:?\d\d)?)?|(Mon|Tue|Wed|Thu|Fri|Sat|Sun), \d\d [A-Z][a-z]{2} \d{4} \d\d:\d\d:\d\d GMT|\b1[5-9]\d{8}(\d{3})?\b`)

func withoutTimes(v any) any {
	if _, ok := timeValue(v); ok {
		return "<time>"
	}
	switch v := v.(type) {
	case string:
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
	return trait{whole.where, whole.path + " " + f.Path, timeless(f.A, f.B, f.Text), whole.on}
}

func rowTrait(d RowDiff) trait {
	aKind, a := viewTraits(d.A)
	bKind, b := viewTraits(d.B)
	values := []any{a, b}
	for _, f := range d.References {
		values = append(values, f.Path, f.A, f.B)
	}
	return trait{"database " + d.Table, aKind + ">" + bKind, timeless(values...), timeless(d.Key)}
}

func fileTrait(d FileDiff) trait {
	side := func(v *FileView) (string, any) {
		if v == nil {
			return "none", nil
		}
		return v.Change, []any{v.Symlink, v.ContentType}
	}
	aKind, a := side(d.A)
	bKind, b := side(d.B)
	return trait{"files " + d.Path, aKind + ">" + bKind, timeless(a, b, d.Text), ""}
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
	return trait{where, d.Change, timeless(d.A, d.B), timeless(m["query"], m["request"])}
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

func exactly(p trait) trait { return p }

func (r *Report) Beyond(known ...*Report) *Report {
	seen := traitsOf(known, exactly)
	return r.keep(func(p trait) bool { return !seen[p] })
}

func (r *Report) Elsewhere(known ...*Report) *Report {
	seen := traitsOf(known, trait.area)
	return r.keep(func(p trait) bool { return !seen[p.area()] })
}

func Repeated(reports []*Report, known ...*Report) *Report {
	places := traitsOf(known, trait.place)
	key := func(p trait) trait {
		if places[p.place()] {
			return p
		}
		return p.area()
	}
	seen := make([]map[trait]bool, len(reports))
	for i, r := range reports {
		seen[i] = traitsOf([]*Report{r}, key)
	}
	return reports[0].keep(func(p trait) bool {
		return !slices.ContainsFunc(seen, func(s map[trait]bool) bool { return !s[key(p)] })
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
