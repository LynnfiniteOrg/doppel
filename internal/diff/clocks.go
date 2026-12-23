package diff

import (
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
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
	return trait{where: withoutIDs(p.where), path: p.path, on: withoutIDs(withoutTimes(p.on))}
}

func (p trait) exact() trait {
	return trait{where: p.where, path: p.path, value: p.value, on: p.on, a: "exact"}
}

func (p trait) timeless() trait {
	return trait{where: p.where, path: p.path, value: withoutTimes(p.value), on: withoutTimes(p.on), a: "timeless"}
}

func (p trait) masked() trait {
	m := p.spot()
	m.value, m.a = withoutIDs(withoutTimes(p.value)), "masked"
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

const sameTimeSeconds = 600

var (
	randomID   = regexp.MustCompile(`(?i)\b(?:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9a-f]{16,})\b`)
	timeInText = regexp.MustCompile(`\d{4}-\d\d-\d\d(?:[T ]\d\d:\d\d(?::\d\d(?:\.\d+)?)?(?:Z|[+-]\d\d(?::?\d\d)?)?)?|(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun), \d\d [A-Z][a-z]{2} \d{4} \d\d:\d\d:\d\d GMT|\b[12]\d{9}(?:\d{3})?(?:\.\d+)?\b`)
)

func withoutIDs(s string) string { return randomID.ReplaceAllString(s, "<id>") }

func withoutTimes(s string) string { return timeInText.ReplaceAllString(s, "<time>") }

func timesIn(s string) []float64 {
	found := timeInText.FindAllString(s, -1)
	out := make([]float64, len(found))
	for i, m := range found {
		out[i] = unixSeconds(m)
	}
	return out
}

func unixSeconds(s string) float64 {
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		if n >= 1e12 {
			n /= 1000
		}
		return n
	}
	layout := time.RFC1123
	if s[4] == '-' {
		n := 10
		if len(s) >= 16 {
			n = 16
		}
		if len(s) >= 19 && s[16] == ':' {
			n = 19
		}
		layout = "2006-01-02T15:04:05"[:n]
		s = strings.Replace(s[:n], " ", "T", 1)
	}
	t, err := time.Parse(layout, s)
	if err != nil {
		return 0
	}
	return float64(t.Unix())
}

func near(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if math.Abs(a[i]-b[i]) > sameTimeSeconds {
			return false
		}
	}
	return true
}

var nothing = joined(nil)

func joined(vs ...any) string {
	var out strings.Builder
	for _, v := range vs {
		out.WriteString(canonical(v))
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
	return trait{whole.where, whole.path + " " + f.Path, joined(f.A, f.B, f.Text), whole.on, joined(f.A), joined(f.B)}
}

func rowTrait(d RowDiff) trait {
	aKind, a := viewTraits(d.A)
	bKind, b := viewTraits(d.B)
	values := []any{a, b}
	for _, f := range d.References {
		values = append(values, f.Path, f.A, f.B)
	}
	return trait{"database " + d.Table, aKind + ">" + bKind, joined(values...), joined(d.Key), joined(a), joined(b)}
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
	return trait{"files " + d.Path, aKind + ">" + bKind, joined(a, b, d.Text), "", joined(a), joined(b)}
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
	return trait{where, d.Change, joined(d.A, d.B), joined(m["query"], m["request"]), joined(d.A), joined(d.B)}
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

func (r *Report) sides() map[trait]bool {
	out := map[trait]bool{}
	r.keep(func(p trait) bool {
		for _, s := range p.sides() {
			out[s] = true
		}
		return true
	})
	return out
}

func anySide(p trait, seen map[trait]bool) bool {
	return slices.ContainsFunc(p.sides(), func(s trait) bool { return seen[s] })
}

func (r *Report) Beyond(known ...*Report) *Report {
	seen, sides, times := map[trait]int{}, map[trait]bool{}, map[trait][][]float64{}
	for _, k := range known {
		maps.Copy(sides, k.sides())
		here := map[trait]int{}
		k.keep(func(p trait) bool {
			at := timesIn(p.value)
			for _, form := range []trait{p.exact(), p.timeless(), p.masked()} {
				here[form]++
				if len(at) > 0 && form.a != "exact" {
					times[form] = append(times[form], at)
				}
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
	explained := func(p trait) bool {
		form := p.timeless()
		if seen[form] == 0 {
			if anySide(p, sides) {
				return false
			}
			form = p.masked()
		}
		at := timesIn(p.value)
		return len(at) == 0 || slices.ContainsFunc(times[form], func(known []float64) bool { return near(at, known) })
	}
	return r.keep(func(p trait) bool {
		e, m := p.exact(), p.masked()
		if left[e] > 0 {
			left[e]--
			return false
		}
		if spare[m] <= 0 || !explained(p) {
			return true
		}
		spare[m]--
		return false
	})
}

func (r *Report) Unexplained(noisy, baseVaries []*Report, usual, found *Report) *Report {
	varies := traitsOf(baseVaries, trait.area)
	noise, sides := traitsOf(noisy, trait.area), usual.sides()
	areas, changed := traitsOf([]*Report{usual, found}, trait.area), traitsOf([]*Report{usual}, trait.place)
	confirmed := traitsOf([]*Report{found}, trait.place)
	return r.keep(func(p trait) bool {
		switch {
		case confirmed[p.place()]:
			return false
		case changed[p.place()]:
			return anySide(p, sides) && !varies[p.area()]
		}
		return areas[p.area()] || !noise[p.area()]
	})
}

func Repeated(reports []*Report, known ...*Report) *Report {
	places := traitsOf(known, trait.place)
	forms := []func(trait) trait{trait.masked, trait.spot, trait.area}
	times := make([]map[trait][][]float64, len(reports))
	for i, r := range reports {
		times[i] = map[trait][][]float64{}
		r.keep(func(p trait) bool {
			if at := timesIn(p.value); len(at) > 0 && places[p.place()] {
				times[i][p.masked()] = append(times[i][p.masked()], at)
			}
			return true
		})
	}
	steady := func(p trait) bool {
		at := timesIn(p.value)
		return len(at) == 0 || !slices.ContainsFunc(times, func(run map[trait][][]float64) bool {
			return !slices.ContainsFunc(run[p.masked()], func(other []float64) bool { return near(at, other) })
		})
	}
	fewest := make([]map[trait]int, len(forms))
	for i, form := range forms {
		for n, r := range reports {
			here := map[trait]int{}
			r.keep(func(p trait) bool { here[form(p)]++; return true })
			if n == 0 {
				fewest[i] = here
				continue
			}
			for p := range fewest[i] {
				fewest[i][p] = min(fewest[i][p], here[p])
			}
		}
	}
	settled := map[trait]bool{}
	reports[0].keep(func(p trait) bool {
		if fewest[1][p.spot()] > 0 {
			settled[p.area()] = true
		}
		return true
	})
	return reports[0].keep(func(p trait) bool {
		form := 2
		switch {
		case places[p.place()]:
			if !steady(p) {
				return false
			}
			form = 0
		case settled[p.area()]:
			form = 1
		}
		key := forms[form](p)
		fewest[form][key]--
		return fewest[form][key] >= 0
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
