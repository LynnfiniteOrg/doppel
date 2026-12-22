package diff

import (
	"slices"
	"strings"
)

const largeBucket = 64

type fit struct{ values, marks int }

func (f fit) compare(g fit) int {
	if f.values != g.values {
		return f.values - g.values
	}
	return f.marks - g.marks
}

func followsArrival(leaf string, v any) bool {
	if isIDField(leaf) || isRef(v) {
		return true
	}
	_, isTime := timeValue(v)
	return isTime
}

func fitOf(x, y *entry) fit {
	var out fit
	for leaf, v := range x.leaves {
		if w, ok := y.leaves[leaf]; !ok || !x.countsInFit(leaf) || !equalCanonical(v, w) {
			continue
		}
		if followsArrival(leaf, v) {
			out.marks++
		} else {
			out.values++
		}
	}
	return out
}

func (e *entry) countsInFit(leaf string) bool {
	return strings.HasPrefix(leaf, "after.") && !e.generatedKey(leaf)
}

func (e *entry) generatedKey(leaf string) bool {
	_, col, _ := strings.Cut(leaf, ".")
	return e.rowKey[col] && (isIDField(leaf) || isRef(e.leaves[leaf]))
}

func (e *entry) hasGeneratedKey() bool {
	for col := range e.rowKey {
		if e.generatedKey("after." + col) {
			return true
		}
	}
	return false
}

func (e *entry) swappable() bool {
	return len(e.rowKey) > 0 && (e.group == "insert" || e.group == "update")
}

func differsOutsideKey(x, y *entry) bool {
	for leaf, v := range x.leaves {
		if w, ok := y.leaves[leaf]; x.countsInFit(leaf) && (!ok || !equalCanonical(v, w)) {
			return true
		}
	}
	return false
}

func pairSwappedRows(a, c []*entry, partner []int, ambiguous []bool) {
	taken := make([]bool, len(c))
	var rows []int
	for i, x := range a {
		j := partner[i]
		if x.swappable() && (j < 0 || differsOutsideKey(x, c[j])) {
			rows = append(rows, i)
		} else if j >= 0 {
			taken[j] = true
		}
	}
	if len(rows) < 2 {
		return
	}
	type place struct{ leaf, value string }
	index := map[place][]int{}
	places := func(e *entry) (out []place) {
		for _, leaf := range e.sortedPaths() {
			if e.countsInFit(leaf) && !followsArrival(leaf, e.leaves[leaf]) {
				out = append(out, place{leaf, e.leafJSON(leaf)})
			}
		}
		return out
	}
	for j, y := range c {
		if !taken[j] && y.swappable() {
			for _, p := range places(y) {
				index[p] = append(index[p], j)
			}
		}
	}
	type candidate struct {
		i, j int
		fit  fit
	}
	var candidates []candidate
	for _, i := range rows {
		seen := map[int]bool{}
		for _, p := range places(a[i]) {
			if len(index[p]) > largeBucket {
				continue
			}
			for _, j := range index[p] {
				if !seen[j] && a[i].group == c[j].group {
					seen[j] = true
					candidates = append(candidates, candidate{i, j, fitOf(a[i], c[j])})
				}
			}
		}
	}
	slices.SortStableFunc(candidates, func(p, q candidate) int {
		if d := q.fit.compare(p.fit); d != 0 {
			return d
		}
		same := func(k candidate) int {
			if partner[k.i] == k.j {
				return 0
			}
			return 1
		}
		return same(p) - same(q)
	})
	twin := map[int]int{}
	for _, k := range candidates {
		if _, done := twin[k.i]; !done && !taken[k.j] {
			twin[k.i], taken[k.j] = k.j, true
		}
	}
	for _, i := range rows {
		if _, done := twin[i]; !done && partner[i] >= 0 && !taken[partner[i]] {
			twin[i], taken[partner[i]] = partner[i], true
		}
	}
	var before, after fit
	for _, i := range rows {
		if j := partner[i]; j >= 0 {
			f := fitOf(a[i], c[j])
			before.values, before.marks = before.values+f.values, before.marks+f.marks
		}
		if j, ok := twin[i]; ok {
			f := fitOf(a[i], c[j])
			after.values, after.marks = after.values+f.values, after.marks+f.marks
		}
	}
	better := after.compare(before)
	for _, i := range rows {
		j, ok := twin[i]
		switch {
		case !ok:
			j = -1
		case j == partner[i]:
			continue
		}
		if better > 0 {
			partner[i], ambiguous[i] = j, false
		} else if better == 0 && a[i].hasGeneratedKey() {
			ambiguous[i] = true
		}
	}
}

func swappedContent(a, c []any) bool {
	content := func(list []any) ([]string, bool) {
		out := make([]string, len(list))
		for i, v := range list {
			if _, ok := v.(map[string]any); !ok {
				return nil, false
			}
			e := listElement(v)
			values := map[string]any{}
			for leaf, v := range e.leaves {
				if !followsArrival(leaf, v) {
					values[leaf] = v
				}
			}
			out[i] = canonical(values)
		}
		return out, true
	}
	x, okA := content(a)
	y, okC := content(c)
	if !okA || !okC || slices.Equal(x, y) {
		return false
	}
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}
