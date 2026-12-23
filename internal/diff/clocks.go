package diff

import (
	"fmt"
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

type place struct{ where, what string }

func fieldPaths(fields []Field) string {
	paths := make([]string, len(fields))
	for i, f := range fields {
		paths[i] = f.Path
		if f.Path == "status" {
			paths[i] += fmt.Sprintf(" %v>%v", f.A, f.B)
		}
	}
	slices.Sort(paths)
	return strings.Join(paths, "\x00")
}

func viewKind(v *ChangeView) string {
	if v == nil {
		return "none"
	}
	return v.Kind
}

func rowPlace(d RowDiff) place {
	return place{"database " + d.Table, viewKind(d.A) + ">" + viewKind(d.B) + " " + fieldPaths(d.Fields)}
}

func filePlace(d FileDiff) place {
	change := func(v *FileView) string {
		if v == nil {
			return "none"
		}
		return v.Change
	}
	return place{"files " + d.Path, change(d.A) + ">" + change(d.B)}
}

func itemPlace(section string, d ItemDiff) place {
	m, where := itemSideMap(d), section
	for _, key := range []string{"service", "kind", "host", "method", "path"} {
		where += " " + stringField(m, key)
	}
	what := d.Change + " " + fieldPaths(d.Fields)
	if d.Change != "changed" {
		what += fmt.Sprint(m["status"])
	}
	return place{where, what}
}

func (r *Report) keep(ok func(place) bool) *Report {
	out := *r
	items := func(section string, list []ItemDiff) []ItemDiff {
		return slices.DeleteFunc(slices.Clone(list), func(d ItemDiff) bool { return !ok(itemPlace(section, d)) })
	}
	out.Setup = nil
	out.Database = slices.DeleteFunc(slices.Clone(r.Database), func(d RowDiff) bool { return !ok(rowPlace(d)) })
	out.Files = slices.DeleteFunc(slices.Clone(r.Files), func(d FileDiff) bool { return !ok(filePlace(d)) })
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

func (r *Report) places(of func(place) place) map[place]bool {
	out := map[place]bool{}
	r.keep(func(p place) bool { out[of(p)] = true; return true })
	return out
}

func (r *Report) without(known []*Report, of func(place) place) *Report {
	seen := map[place]bool{}
	for _, k := range known {
		for p := range k.places(of) {
			seen[p] = true
		}
	}
	return r.keep(func(p place) bool { return !seen[of(p)] })
}

func (r *Report) Beyond(known ...*Report) *Report {
	return r.without(known, func(p place) place { return p })
}

func (r *Report) Elsewhere(known ...*Report) *Report { return r.without(known, whereOnly) }

func whereOnly(p place) place { return place{where: p.where} }

func (r *Report) InAll(others []*Report) *Report {
	seen := make([]map[place]bool, len(others))
	for i, o := range others {
		seen[i] = o.places(whereOnly)
	}
	return r.keep(func(p place) bool {
		return !slices.ContainsFunc(seen, func(s map[place]bool) bool { return !s[whereOnly(p)] })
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
