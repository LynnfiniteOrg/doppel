package diff

import (
	"fmt"
	"sort"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
)

func compareNaive(a, b, control *Side) *Report {
	r := &Report{A: a.Name, B: b.Name, Setup: []SetupDiff{}, Database: []RowDiff{}, Files: []FileDiff{}, Calls: []ItemDiff{}, Emails: []ItemDiff{}, SMS: []ItemDiff{}, Responses: []ItemDiff{}, Blocked: []ItemDiff{}, Noise: []string{}, Warnings: []string{}}
	if control != nil {
		r.Control = control.Name
	}
	r.compareSetup(a, b)
	r.compareDatabaseNaive(a, b, control)
	r.compareFiles(a, b, control)
	aSec, bSec := split(a.Calls), split(b.Calls)
	var cSec sections
	if control != nil {
		cSec = split(control.Calls)
	}
	r.Calls = r.compareItemsNaive("calls", aSec.calls, bSec.calls, cSec.calls, control != nil, callIdentity)
	r.Emails = r.compareItemsNaive("emails", aSec.emails, bSec.emails, cSec.emails, control != nil, emailIdentity)
	r.SMS = r.compareItemsNaive("sms", aSec.sms, bSec.sms, cSec.sms, control != nil, smsIdentity)
	for _, sec := range fakes.Sections() {
		items := r.compareSectionNaive(sec, aSec.extra[sec.Name], bSec.extra[sec.Name], cSec.extra[sec.Name], control != nil)
		if len(items) > 0 {
			if r.Extra == nil {
				r.Extra = map[string][]ItemDiff{}
			}
			r.Extra[sec.Name] = items
		}
	}
	r.Responses = r.compareItemsNaive("responses", aSec.responses, bSec.responses, cSec.responses, control != nil, callIdentity)
	r.Blocked = r.compareItemsNaive("blocked", aSec.blocked, bSec.blocked, cSec.blocked, control != nil, callIdentity)
	r.checkReferences()
	sort.Strings(r.Noise)
	r.Equal = len(r.Setup)+len(r.Database)+len(r.Files)+len(r.Calls)+len(r.Emails)+len(r.SMS)+r.extraCount()+len(r.Responses)+len(r.Blocked) == 0
	r.Summary = r.BuildSummary()
	return r
}

func (r *Report) compareDatabaseNaive(a, b, control *Side) {
	names := map[string]bool{}
	for n := range a.Changes {
		names[n] = true
	}
	for n := range b.Changes {
		names[n] = true
	}
	for _, name := range sortedKeys(names) {
		key := keyOf(a.Changes[name], b.Changes[name])
		ea, eb := rowEntries(a.Changes[name]), rowEntries(b.Changes[name])
		if control != nil {
			r.learnNaive("table "+name, ea, rowEntries(control.Changes[name]), func(x, y *entry) bool { return true })
			r.noiseNames(func(_ *entry, leaf string) string {
				_, col, _ := strings.Cut(leaf, ".")
				return "database." + name + "." + col
			}, ea)
		}
		r.Database = append(r.Database, r.compareRowsNaive(name, key, ea, eb)...)
	}
}

func (r *Report) compareRowsNaive(table string, key []string, a, b []*entry) []RowDiff {
	usedB := make([]bool, len(b))
	matchedA := make([]bool, len(a))
	match := func(sameKey bool) {
		for i, x := range a {
			if matchedA[i] {
				continue
			}
			for j, y := range b {
				if !usedB[j] && (x.key == y.key) == sameKey && x.group == y.group && sameUnderNoiseNaive(x, y) {
					usedB[j], matchedA[i] = true, true
					r.matches = append(r.matches, match{x: x, y: y, table: table})
					break
				}
			}
		}
	}
	match(true)
	match(false)
	var out []RowDiff
	pair := func(x, y *entry, keyed bool) RowDiff {
		d := RowDiff{Table: table}
		if keyed && len(key) > 0 {
			_, k, _ := strings.Cut(x.key, "|")
			d.Key = keyValues(key, k)
		}
		if x != nil {
			d.A = rowView(x, x, !keyed)
		}
		if y != nil {
			d.B = rowView(y, x, !keyed)
		}
		if x != nil && y != nil {
			d.Fields = reportedFieldsNaive(x, y)
		}
		return d
	}
	for i, x := range a {
		if matchedA[i] {
			continue
		}
		for j, y := range b {
			if !usedB[j] && x.key == y.key {
				usedB[j], matchedA[i] = true, true
				out = append(out, pair(x, y, true))
				break
			}
		}
	}
	for i, x := range a {
		if matchedA[i] || !keyIsNoise(x, key) {
			continue
		}
		best, bestScore := -1, -1.0
		for j, y := range b {
			if s := scoreNaive(x, y); !usedB[j] && x.group == y.group && s > bestScore {
				best, bestScore = j, s
			}
		}
		if best >= 0 {
			usedB[best], matchedA[i] = true, true
			out = append(out, pair(x, b[best], false))
		}
	}
	for i, x := range a {
		if !matchedA[i] {
			d := pair(x, nil, !keyIsNoise(x, key))
			out = append(out, d)
		}
	}
	for j, y := range b {
		if !usedB[j] {
			d := RowDiff{Table: table, B: rowView(y, nil, len(key) == 0)}
			if len(key) > 0 {
				_, k, _ := strings.Cut(y.key, "|")
				d.Key = keyValues(key, k)
			}
			out = append(out, d)
		}
	}
	return out
}

func (r *Report) compareItemsNaive(section string, a, b, c []map[string]any, haveControl bool, identity func(map[string]any) string) []ItemDiff {
	return r.compareEntriesNaive(section, itemEntries, a, b, c, haveControl, identity)
}

func (r *Report) compareEntriesNaive(section string, entries func([]map[string]any) []*entry, a, b, c []map[string]any, haveControl bool, identity func(map[string]any) string) []ItemDiff {
	ea, eb := entries(a), entries(b)
	if haveControl {
		r.learnNaive(section, ea, entries(c), pathsCompatible)
		r.noiseNames(func(e *entry, leaf string) string {
			if strings.HasPrefix(leaf, "path/") {
				leaf = "(path id)"
			}
			return section + ": " + itemWhere(e) + " " + leaf
		}, ea)
	}
	n, m := len(ea), len(eb)
	lcs := make([][]int32, n+1)
	for i := range lcs {
		lcs[i] = make([]int32, m+1)
	}
	same := func(i, j int) bool { return sameUnderNoiseNaive(ea[i], eb[j]) }
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if same(i, j) {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	out := []ItemDiff{}
	var onlyA, onlyB []*entry
	shown := func(e, noiseFrom *entry) map[string]any {
		if noiseFrom == nil || len(noiseFrom.noise) == 0 {
			return e.value
		}
		return mask(e.value, "", noiseFrom.noise).(map[string]any)
	}
	flush := func() {
		used := make([]bool, len(onlyB))
		for _, x := range onlyA {
			paired := false
			for j, y := range onlyB {
				if !used[j] && identity(shown(x, x)) == identity(shown(y, x)) {
					used[j], paired = true, true
					out = append(out, ItemDiff{Change: "changed", A: shown(x, x), B: shown(y, x), Fields: reportedFieldsNaive(x, y)})
					break
				}
			}
			if !paired {
				out = append(out, ItemDiff{Change: "only_in_a", A: shown(x, x)})
			}
		}
		for j, y := range onlyB {
			if !used[j] {
				out = append(out, ItemDiff{Change: "only_in_b", B: y.value})
			}
		}
		onlyA, onlyB = nil, nil
	}
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && same(i, j):
			flush()
			r.matches = append(r.matches, match{x: ea[i], y: eb[j], section: section})
			i++
			j++
		case j >= m || (i < n && lcs[i+1][j] >= lcs[i][j+1]):
			onlyA = append(onlyA, ea[i])
			i++
		default:
			onlyB = append(onlyB, eb[j])
			j++
		}
	}
	flush()
	return out
}

func (r *Report) compareSectionNaive(s fake.Section, a, b, c []map[string]any, haveControl bool) []ItemDiff {
	entries := func(items []map[string]any) []*entry {
		out := make([]*entry, len(items))
		for i, item := range items {
			key := sectionKey(s, item)
			path, _ := item["path"].(string)
			out[i] = newEntry(key+" "+path, key, item)
			out[i].shape = fmt.Sprint(item["status"])
			out[i].where = key
		}
		markIds(out)
		return out
	}
	return r.compareEntriesNaive(s.Name, entries, a, b, c, haveControl, func(item map[string]any) string { return sectionKey(s, item) })
}

func scoreNaive(x, y *entry) float64 {
	equal, partial := 0, 0.0
	for _, k := range sortedKeys(x.leaves) {
		w, ok := y.leaves[k]
		if !ok {
			continue
		}
		if canonical(x.leaves[k]) == canonical(w) {
			equal++
			continue
		}
		a, aok := x.leaves[k].(string)
		b, bok := w.(string)
		if aok && bok {
			partial += 0.9 * likeness(a, b)
		}
	}
	return float64(equal) + partial
}

func pairUpNaive(xs, ys []*entry, compatible func(x, y *entry) bool) (partner []int, ambiguous []bool) {
	partner = make([]int, len(xs))
	ambiguous = make([]bool, len(xs))
	used := make([]bool, len(ys))
	for i := range partner {
		partner[i] = -1
	}
	type cand struct {
		i, j int
		s    float64
	}
	phase := func(ok func(x, y *entry) bool) {
		var cands []cand
		for i, x := range xs {
			if partner[i] >= 0 {
				continue
			}
			for j, y := range ys {
				if used[j] || !ok(x, y) {
					continue
				}
				s := scoreNaive(x, y)
				if s >= 0.5*float64(max(len(x.leaves), len(y.leaves))) {
					cands = append(cands, cand{i, j, s})
				}
			}
		}
		sort.SliceStable(cands, func(a, b int) bool { return cands[a].s > cands[b].s })
		for _, c := range cands {
			if partner[c.i] >= 0 || used[c.j] {
				continue
			}
			partner[c.i] = c.j
			used[c.j] = true
			chosen := noiseOfNaive(xs[c.i], ys[c.j])
			for _, d := range cands {
				if d.i == c.i && d.j != c.j && !used[d.j] && d.s > c.s-1e-9 && noiseOfNaive(xs[c.i], ys[d.j]) != chosen {
					ambiguous[c.i] = true
				}
			}
		}
	}
	phase(func(x, y *entry) bool { return x.key == y.key })
	phase(func(x, y *entry) bool { return x.group == y.group && compatible(x, y) })
	return partner, ambiguous
}

func noiseOfNaive(x, y *entry) string {
	var leaves []string
	for leaf, v := range x.leaves {
		if w, ok := y.leaves[leaf]; ok && canonical(v) != canonical(w) {
			leaves = append(leaves, leaf)
		}
	}
	sort.Strings(leaves)
	return strings.Join(leaves, "\n")
}

func (r *Report) learnNaive(where string, a, c []*entry, compatible func(x, y *entry) bool) {
	partner, ambiguous := pairUpNaive(a, c, compatible)
	pairSwappedRows(a, c, partner, ambiguous)
	unpaired, unclear, reorderedLists := 0, 0, 0
	for i, x := range a {
		x.noise = map[string]bool{}
		x.strNoise = map[string]*template{}
		switch {
		case partner[i] < 0:
			unpaired++
			continue
		case ambiguous[i] || x.shape != c[partner[i]].shape:
			unclear++
			continue
		}
		y := c[partner[i]]
		reordered := map[string]bool{}
		misaligned(x.value, y.value, "", reordered)
		if len(reordered) > 0 {
			reorderedLists++
		}
		for leaf, v := range x.leaves {
			w, ok := y.leaves[leaf]
			if !ok || canonical(v) == canonical(w) || underAny(leaf, reordered) {
				continue
			}
			if x.learnable != nil && !x.learnable(y, leaf) {
				continue
			}
			x.noise[leaf] = true
			if as, ok := v.(string); ok {
				if cs, ok := w.(string); ok {
					if t := newTemplate(as, cs); t != nil {
						x.strNoise[leaf] = t
					}
				}
			}
		}
	}
	if len(a) != len(c) {
		r.Warnings = append(r.Warnings, fmt.Sprintf("%s: the control fork has %d and %s has %d", where, len(c), r.A, len(a)))
	}
	if unpaired > 0 {
		r.Warnings = append(r.Warnings, fmt.Sprintf("%s: %d of %s's had no counterpart in the control fork, so nothing is ignored for them", where, unpaired, r.A))
	}
	if reorderedLists > 0 {
		r.Warnings = append(r.Warnings, fmt.Sprintf("%s: %d of %s's hold lists the control fork returned in another order, so nothing in those lists is ignored", where, reorderedLists, r.A))
	}
	if unclear > 0 {
		r.Warnings = append(r.Warnings, fmt.Sprintf("%s: for %d of %s's the control fork did something different or matched several equally well, so nothing is ignored for them", where, unclear, r.A))
	}
}

func sameUnderNoiseNaive(x, y *entry) bool {
	if len(x.noise) == 0 {
		return canonical(x.value) == canonical(y.value)
	}
	return len(differingLeavesNaive(x, y)) == 0
}

func differingLeavesNaive(x, y *entry) []Field {
	paths := map[string]bool{}
	for p := range x.leaves {
		paths[p] = true
	}
	for p := range y.leaves {
		paths[p] = true
	}
	var out []Field
	for _, p := range sortedKeys(paths) {
		av, aok := x.leaves[p]
		bv, bok := y.leaves[p]
		if aok && bok && (canonical(av) == canonical(bv) || ignorable(x, y, p, av, bv)) {
			continue
		}
		out = append(out, Field{Path: p, A: av, B: bv})
	}
	return out
}

func reportedFieldsNaive(x, y *entry) []Field {
	out := differingLeavesNaive(x, y)
	for i, f := range out {
		if !x.noise[f.Path] {
			continue
		}
		out[i].A = noiseValue
		as, aok := f.A.(string)
		bs, bok := f.B.(string)
		if t := x.strNoise[f.Path]; t != nil && aok {
			var b string
			out[i].A, b = t.masked(as, bs)
			if bok {
				out[i].B = b
			}
		}
	}
	return out
}
