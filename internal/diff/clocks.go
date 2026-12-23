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

type trait struct {
	where, path, on, a, b, rest string

	field bool
	clock float64
}

func (r *Report) At(clock time.Time) *Report {
	r.clock = float64(clock.Unix())
	return r
}

func (p trait) endpoint() trait { return trait{where: p.where} }

func (p trait) fieldAnyRecord() trait { return trait{where: p.where, path: p.path} }

func (p trait) fieldThisRecord() trait {
	return trait{where: p.where, path: p.path, on: p.withoutTimes(p.on)}
}

func (p trait) fieldAnyIndex() trait {
	if !p.field {
		return trait{where: p.where}
	}
	path, _, _ := strings.Cut(p.path, "[")
	return trait{where: p.where, path: path, field: true}
}

func (p trait) value() reading {
	return readingOf(joined(p.on)+p.a+p.b+p.rest, p.clock)
}

func (p trait) sides() []side {
	if p.a == nothing || p.b == nothing {
		return nil
	}
	return []side{{"a", readingOf(p.a, p.clock)}, {"b", readingOf(p.b, p.clock)}}
}

type side struct {
	name  string
	value reading
}

type reading struct {
	text  string
	times []float64
}

const (
	sameTimeSeconds  = 600
	unixTimeWithin   = 366 * 24 * 60 * 60
	firstMillisecond = 1e12
)

var timeInText = regexp.MustCompile(`\d{1,2}:\d\d(?::\d\d(?:\.\d+)?)?|\b[12]\d{9}(?:\d{3})?(?:\.\d+)?\b`)

func timeOf(s string, clock float64) (seconds float64, ok bool) {
	hours, rest, clockFace := strings.Cut(s, ":")
	if clockFace {
		minutes, sec, _ := strings.Cut(rest, ":")
		for _, part := range []string{hours, minutes, sec} {
			n, _ := strconv.ParseFloat(part, 64)
			seconds = seconds*60 + n
		}
		return seconds, true
	}
	seconds, _ = strconv.ParseFloat(s, 64)
	if seconds >= firstMillisecond {
		seconds /= 1000
	}
	return seconds, math.Abs(seconds-clock) <= unixTimeWithin
}

func readingOf(s string, clock float64) reading {
	var r reading
	r.text = timeInText.ReplaceAllStringFunc(s, func(found string) string {
		t, ok := timeOf(found, clock)
		if !ok {
			return found
		}
		r.times = append(r.times, t)
		return "<time>"
	})
	return r
}

func (p trait) withoutTimes(s string) string { return readingOf(s, p.clock).text }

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
	return trait{where: whole.where, path: whole.path + " " + f.Path, on: whole.on, a: joined(f.A), b: joined(f.B), rest: f.Text, field: true}
}

func rowTrait(d RowDiff) trait {
	aKind, a := viewTraits(d.A)
	bKind, b := viewTraits(d.B)
	var references []any
	for _, f := range d.References {
		references = append(references, f.Path, f.A, f.B)
	}
	return trait{where: "database " + d.Table, path: aKind + ">" + bKind, on: joined(d.Key), a: joined(a), b: joined(b), rest: joined(references...)}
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
	return trait{where: "files " + d.Path, path: aKind + ">" + bKind, a: joined(a), b: joined(b), rest: d.Text}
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
	return trait{where: where, path: d.Change, on: joined(m["query"], m["request"]), a: joined(d.A), b: joined(d.B)}
}

func keepFields(fields []Field, whole trait, ok func(trait) bool) ([]Field, bool) {
	if len(fields) == 0 {
		return fields, ok(whole)
	}
	kept := slices.DeleteFunc(slices.Clone(fields), func(f Field) bool { return !ok(fieldTrait(whole, f)) })
	return kept, len(kept) > 0
}

func (r *Report) keep(chosen func(trait) bool) *Report {
	out := *r
	ok := func(p trait) bool {
		p.clock = r.clock
		return chosen(p)
	}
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
			here[p.fieldAnyRecord()] = append(here[p.fieldAnyRecord()], p.value())
			u.sides[p.fieldAnyRecord()] = append(u.sides[p.fieldAnyRecord()], p.sides()...)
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
		return slices.ContainsFunc(u.sides[p.fieldAnyRecord()], func(o side) bool { return s.name == o.name && s.value.same(o.value) })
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
		rest := values[p.fieldAnyRecord()]
		if isKnown[i] = take(&rest, p.value()); isKnown[i] {
			values[p.fieldAnyRecord()] = rest
			u.places[p.fieldAnyRecord()]--
		}
	}
	for i, p := range traits {
		switch {
		case isKnown[i]:
		case u.places[p.fieldAnyRecord()] <= 0 || u.seen(p):
			isFresh[i] = true
		default:
			u.places[p.fieldAnyRecord()]--
			isUnclear[i] = true
		}
	}
	return r.pick(isFresh), r.pick(isUnclear)
}

type totals struct{ a, b map[string]int }

func totalsOf(r *Report) map[trait]totals {
	out := map[trait]totals{}
	for _, p := range r.traits() {
		t, ok := out[p.fieldAnyIndex()]
		if !ok {
			t = totals{map[string]int{}, map[string]int{}}
			out[p.fieldAnyIndex()] = t
		}
		a, b := p.withoutTimes(p.a), p.withoutTimes(p.b)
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
	for field, t := range out {
		none := func(_ string, n int) bool { return n == 0 }
		maps.DeleteFunc(t.a, none)
		maps.DeleteFunc(t.b, none)
		if len(t.a)+len(t.b) == 0 {
			delete(out, field)
		}
	}
	return out
}

func changedTotals(reports, baseVaries []*Report) map[trait]totals {
	out := totalsOf(reports[0])
	for _, r := range reports[1:] {
		next := totalsOf(r)
		maps.DeleteFunc(out, func(field trait, t totals) bool {
			return !maps.Equal(t.a, next[field].a) || !maps.Equal(t.b, next[field].b)
		})
	}
	for _, r := range baseVaries {
		for field := range totalsOf(r) {
			delete(out, field)
		}
	}
	return out
}

func (t totals) takes(p trait) bool {
	a, b := p.withoutTimes(p.a), p.withoutTimes(p.b)
	if t.a[a] <= 0 || t.b[b] <= 0 {
		return false
	}
	t.a[a]--
	t.b[b]--
	return true
}

func Confirmed(reports, baseVaries, known []*Report) *Report {
	changedBefore, varies, total := setOf(known, trait.fieldAnyRecord), setOf(baseVaries, trait.fieldAnyIndex), changedTotals(reports, baseVaries)
	left := make([]map[trait][]reading, len(reports))
	for i, r := range reports {
		left[i] = map[trait][]reading{}
		for _, p := range r.traits() {
			left[i][p.fieldThisRecord()] = append(left[i][p.fieldThisRecord()], p.value())
		}
	}
	alwaysElsewhere := elsewhereEachTime(reports, baseVaries, left)
	return reports[0].keep(func(p trait) bool {
		itemVaries, fieldVaries, isKnown := varies[p.endpoint()], varies[p.fieldAnyIndex()], changedBefore[p.fieldAnyRecord()]
		switch {
		case itemVaries:
			return false
		case alwaysElsewhere[p.endpoint()] && !isKnown:
			return true
		case fieldVaries:
			return !isKnown && total[p.fieldAnyIndex()].takes(p)
		}
		return takeFromEach(left, p, isKnown)
	})
}

func elsewhereEachTime(reports, baseVaries []*Report, left []map[trait][]reading) map[trait]bool {
	out := setOf(reports[:1], trait.endpoint)
	for _, r := range reports {
		here := setOf([]*Report{r}, trait.endpoint)
		maps.DeleteFunc(out, func(p trait, _ bool) bool { return !here[p] })
	}
	for p := range setOf(baseVaries, trait.endpoint) {
		delete(out, p)
	}
	for _, p := range reports[0].traits() {
		if !slices.ContainsFunc(left, func(run map[trait][]reading) bool { return len(run[p.fieldThisRecord()]) == 0 }) {
			delete(out, p.endpoint())
		}
	}
	return out
}

func takeFromEach(left []map[trait][]reading, p trait, sameValue bool) bool {
	rests := make([][]reading, len(left))
	for i, run := range left {
		rest := run[p.fieldThisRecord()]
		if len(rest) == 0 || sameValue && !take(&rest, p.value()) {
			return false
		}
		if !sameValue {
			rest = rest[1:]
		}
		rests[i] = rest
	}
	for i, run := range left {
		run[p.fieldThisRecord()] = rests[i]
	}
	return true
}

func (r *Report) Unsettled(confirmed *Report, baseVaries, known []*Report) (varied, unclear *Report) {
	done, changed, varies := setOf([]*Report{confirmed}, trait.fieldAnyRecord), setOf(known, trait.endpoint), setOf(baseVaries, trait.endpoint)
	noise := func(p trait) bool { return changed[p.endpoint()] && varies[p.endpoint()] }
	varied = r.keep(func(p trait) bool { return !done[p.fieldAnyRecord()] && !noise(p) })
	return varied, r.keep(func(p trait) bool { return !done[p.fieldAnyRecord()] && noise(p) })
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
