package diff

import (
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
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

type trait struct {
	where, path, on, a, b, rest string

	field bool
}

func (p trait) place() trait { return trait{where: p.where, path: p.path} }

func (p trait) endpoint() trait { return trait{where: p.where} }

func (p trait) spot() trait { return trait{where: p.where, path: p.path, on: withoutTimes(p.on)} }

func (p trait) region() trait {
	if !p.field {
		return trait{where: p.where}
	}
	path, _, _ := strings.Cut(p.path, "[")
	return trait{where: p.where, path: path, field: true}
}

func (p trait) value() reading {
	return readingOf(joined(p.on) + p.a + p.b + p.rest)
}

func (p trait) sides() []side {
	if p.a == nothing || p.b == nothing {
		return nil
	}
	return []side{{"a", readingOf(p.a)}, {"b", readingOf(p.b)}}
}

type side struct {
	name  string
	value reading
}

type reading struct {
	text  string
	times []float64
}

const sameTimeSeconds = 600

var timeInText = regexp.MustCompile(`(\d{1,2}):(\d\d)(?::(\d\d)(?:\.\d+)?)?|\b[12]\d{9}(?:\d{3})?(?:\.\d+)?\b`)

func withoutTimes(s string) string { return timeInText.ReplaceAllString(s, "<time>") }

func readingOf(s string) reading {
	r := reading{text: withoutTimes(s)}
	for _, m := range timeInText.FindAllStringSubmatch(s, -1) {
		n, _ := strconv.ParseFloat(m[0], 64)
		if m[1] != "" {
			n = 0
			for _, part := range m[1:] {
				v, _ := strconv.Atoi(part)
				n = n*60 + float64(v)
			}
		} else if n >= 1e12 {
			n /= 1000
		}
		r.times = append(r.times, n)
	}
	return r
}

func (r reading) same(o reading) bool {
	return r.text == o.text && slices.EqualFunc(r.times, o.times, func(a, b float64) bool { return math.Abs(a-b) <= sameTimeSeconds })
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
	return trait{whole.where, whole.path + " " + f.Path, whole.on, joined(f.A), joined(f.B), f.Text, true}
}

func rowTrait(d RowDiff) trait {
	aKind, a := viewTraits(d.A)
	bKind, b := viewTraits(d.B)
	var references []any
	for _, f := range d.References {
		references = append(references, f.Path, f.A, f.B)
	}
	return trait{"database " + d.Table, aKind + ">" + bKind, joined(d.Key), joined(a), joined(b), joined(references...), false}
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
	return trait{"files " + d.Path, aKind + ">" + bKind, "", joined(a), joined(b), d.Text, false}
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
	return trait{where, d.Change, joined(m["query"], m["request"]), joined(d.A), joined(d.B), "", false}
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
	for _, name := range slices.Sorted(maps.Keys(r.Extra)) {
		if list := items(name, r.Extra[name]); len(list) > 0 {
			if out.Extra == nil {
				out.Extra = map[string][]ItemDiff{}
			}
			out.Extra[name] = list
		}
	}
	out.finish()
	return &out
}

func (r *Report) traits() []trait {
	var out []trait
	r.keep(func(p trait) bool { out = append(out, p); return true })
	return out
}

func (r *Report) pick(ok []bool) *Report {
	i := -1
	return r.keep(func(trait) bool { i++; return ok[i] })
}

func setOf(reports []*Report, of func(trait) trait) map[trait]bool {
	out := map[trait]bool{}
	for _, r := range reports {
		for _, p := range r.traits() {
			out[of(p)] = true
		}
	}
	return out
}

type usual struct {
	values map[trait][]reading
	sides  map[trait][]side
	places map[trait]int
}

func usualOf(known []*Report) usual {
	u := usual{map[trait][]reading{}, map[trait][]side{}, map[trait]int{}}
	for _, k := range known {
		here := map[trait][]reading{}
		for _, p := range k.traits() {
			here[p.place()] = append(here[p.place()], p.value())
			u.sides[p.place()] = append(u.sides[p.place()], p.sides()...)
		}
		for place, values := range here {
			u.places[place] = max(u.places[place], len(values))
			spare := slices.Clone(u.values[place])
			for _, v := range values {
				if !take(&spare, v) {
					u.values[place] = append(u.values[place], v)
				}
			}
		}
	}
	return u
}

func take(from *[]reading, v reading) bool {
	i := slices.IndexFunc(*from, v.same)
	if i == 0 {
		*from = (*from)[1:]
	} else if i > 0 {
		*from = slices.Delete(*from, i, i+1)
	}
	return i >= 0
}

func (u usual) seen(p trait) bool {
	return slices.ContainsFunc(p.sides(), func(s side) bool {
		return slices.ContainsFunc(u.sides[p.place()], func(o side) bool { return s.name == o.name && s.value.same(o.value) })
	})
}

func (r *Report) Against(known ...*Report) (fresh, unclear *Report) {
	u, traits := usualOf(known), r.traits()
	isKnown, isFresh, isUnclear := make([]bool, len(traits)), make([]bool, len(traits)), make([]bool, len(traits))
	values := map[trait][]reading{}
	for place, v := range u.values {
		values[place] = slices.Clone(v)
	}
	for i, p := range traits {
		rest := values[p.place()]
		if isKnown[i] = take(&rest, p.value()); isKnown[i] {
			values[p.place()] = rest
			u.places[p.place()]--
		}
	}
	for i, p := range traits {
		switch {
		case isKnown[i]:
		case u.places[p.place()] <= 0 || u.seen(p):
			isFresh[i] = true
		default:
			u.places[p.place()]--
			isUnclear[i] = true
		}
	}
	return r.pick(isFresh), r.pick(isUnclear)
}

type totals struct{ a, b map[string]int }

func totalsOf(r *Report) map[trait]totals {
	out := map[trait]totals{}
	for _, p := range r.traits() {
		t, ok := out[p.region()]
		if !ok {
			t = totals{map[string]int{}, map[string]int{}}
			out[p.region()] = t
		}
		a, b := withoutTimes(p.a), withoutTimes(p.b)
		if t.b[a] > 0 {
			t.b[a]--
		} else {
			t.a[a]++
		}
		if t.a[b] > 0 {
			t.a[b]--
		} else {
			t.b[b]++
		}
	}
	for region, t := range out {
		none := func(_ string, n int) bool { return n == 0 }
		maps.DeleteFunc(t.a, none)
		maps.DeleteFunc(t.b, none)
		if len(t.a)+len(t.b) == 0 {
			delete(out, region)
		}
	}
	return out
}

func changedTotals(reports, baseVaries []*Report) map[trait]totals {
	out := totalsOf(reports[0])
	for _, r := range reports[1:] {
		next := totalsOf(r)
		maps.DeleteFunc(out, func(region trait, t totals) bool {
			return !maps.Equal(t.a, next[region].a) || !maps.Equal(t.b, next[region].b)
		})
	}
	for _, r := range baseVaries {
		for region := range totalsOf(r) {
			delete(out, region)
		}
	}
	return out
}

func (t totals) takes(p trait) bool {
	a, b := withoutTimes(p.a), withoutTimes(p.b)
	if t.a[a] <= 0 || t.b[b] <= 0 {
		return false
	}
	t.a[a]--
	t.b[b]--
	return true
}

func Confirmed(reports, baseVaries, known []*Report) *Report {
	total := changedTotals(reports, baseVaries)
	places, varies := setOf(known, trait.place), setOf(baseVaries, trait.region)
	left := make([]map[trait][]reading, len(reports))
	for i, r := range reports {
		left[i] = map[trait][]reading{}
		for _, p := range r.traits() {
			left[i][p.spot()] = append(left[i][p.spot()], p.value())
		}
	}
	apart := setOf(reports[:1], trait.endpoint)
	for _, r := range reports {
		here := setOf([]*Report{r}, trait.endpoint)
		maps.DeleteFunc(apart, func(p trait, _ bool) bool { return !here[p] })
	}
	for p := range setOf(baseVaries, trait.endpoint) {
		delete(apart, p)
	}
	for _, p := range reports[0].traits() {
		if !slices.ContainsFunc(left, func(run map[trait][]reading) bool { return len(run[p.spot()]) == 0 }) {
			delete(apart, p.endpoint())
		}
	}
	return reports[0].keep(func(p trait) bool {
		if varies[p.endpoint()] {
			return false
		}
		if apart[p.endpoint()] && !places[p.place()] {
			return true
		}
		if varies[p.region()] {
			return !places[p.place()] && total[p.region()].takes(p)
		}
		for _, run := range left {
			rest := run[p.spot()]
			if places[p.place()] {
				if !take(&rest, p.value()) {
					return false
				}
			} else if len(rest) == 0 {
				return false
			} else {
				rest = rest[1:]
			}
			run[p.spot()] = rest
		}
		return true
	})
}

func (r *Report) Unsettled(confirmed *Report, baseVaries, known []*Report) (varied, unclear *Report) {
	done, changed, varies := setOf([]*Report{confirmed}, trait.place), setOf(known, trait.endpoint), setOf(baseVaries, trait.endpoint)
	noise := func(p trait) bool { return changed[p.endpoint()] && varies[p.endpoint()] }
	varied = r.keep(func(p trait) bool { return !done[p.place()] && !noise(p) })
	return varied, r.keep(func(p trait) bool { return !done[p.place()] && noise(p) })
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
