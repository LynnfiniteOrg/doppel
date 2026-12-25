package diff

import (
	"encoding/json"
	"fmt"
	"math/big"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type entry struct {
	key       string
	group     string
	value     map[string]any
	leaves    map[string]any
	noise     map[string]bool
	strNoise  map[string]*template
	learnable func(partner *entry, leaf string) bool
	path      []string
	ids       map[int]bool
	shape     string
	where     string
	span      *record.Span
	turn      int
	reordered []string
	statedKey string

	canon     *string
	leafCanon map[string]string
	paths     []string
}

func (e *entry) canonical() string {
	if e.canon == nil {
		s := canonical(e.value)
		e.canon = &s
	}
	return *e.canon
}

func (e *entry) leafJSON(leaf string) string {
	if s, ok := e.leafCanon[leaf]; ok {
		return s
	}
	if e.leafCanon == nil {
		e.leafCanon = make(map[string]string, len(e.leaves))
	}
	s := canonical(e.leaves[leaf])
	e.leafCanon[leaf] = s
	return s
}

func sameLeaf(x, y *entry, leaf string) bool {
	return equalCanonical(x.leaves[leaf], y.leaves[leaf])
}

func (e *entry) sortedPaths() []string {
	if e.paths == nil {
		e.paths = sortedKeys(e.leaves)
	}
	return e.paths
}

func newEntry(key, group string, value map[string]any) *entry {
	return newEntryWithCache(key, group, value, nil)
}

func newEntryWithCache(key, group string, value map[string]any, cache map[joinKey]string) *entry {
	e := &entry{key: key, group: group, value: value, leaves: make(map[string]any, shallowLeafEstimate(value))}
	if p, ok := value["path"].(string); ok {
		e.path = strings.Split(p, "/")
	}
	flattenEntry(value, "", e.leaves, e.path, cache)
	return e
}

func score(x, y *entry) float64 {
	equal := 0
	partialCount := 0
	var firstKey string
	var firstPartial float64
	var stackMulti [8]string
	var multi []string
	for k, v := range x.leaves {
		w, ok := y.leaves[k]
		if !ok {
			continue
		}
		if equalCanonical(v, w) {
			equal++
			continue
		}
		a, aok := v.(string)
		b, bok := w.(string)
		if aok && bok {
			switch partialCount {
			case 0:
				firstKey = k
				firstPartial = 0.9 * likeness(a, b)
				partialCount = 1
			case 1:
				multi = append(stackMulti[:0], firstKey, k)
				partialCount = 2
			default:
				multi = append(multi, k)
				partialCount++
			}
		}
	}
	if partialCount <= 1 {
		return float64(equal) + firstPartial
	}
	slices.Sort(multi)
	partial := 0.0
	for _, k := range multi {
		a := x.leaves[k].(string)
		b := y.leaves[k].(string)
		partial += 0.9 * likeness(a, b)
	}
	return float64(equal) + partial
}

func exactScore(x, y *entry) *big.Rat {
	total := new(big.Rat)
	for k, v := range x.leaves {
		w, ok := y.leaves[k]
		if !ok {
			continue
		}
		if sameLeaf(x, y, k) {
			total.Add(total, big.NewRat(1, 1))
			continue
		}
		a, aok := v.(string)
		b, bok := w.(string)
		if aok && bok {
			covered, n := likenessParts(a, b)
			total.Add(total, big.NewRat(int64(9*covered), int64(10*n)))
		}
	}
	return total
}

const nearScores = 1e-9

func compareScores(s float64, x, y *entry, t float64, u, v *entry) int {
	switch {
	case s > t+nearScores:
		return 1
	case s < t-nearScores:
		return -1
	}
	return exactScore(x, y).Cmp(exactScore(u, v))
}

func atLeastHalf(s float64, x, y *entry, n int) bool {
	half := 0.5 * float64(n)
	switch {
	case s > half+nearScores:
		return true
	case s < half-nearScores:
		return false
	}
	return exactScore(x, y).Cmp(big.NewRat(int64(n), 2)) >= 0
}

func likeness(a, b string) float64 {
	covered, n := likenessParts(a, b)
	return float64(covered) / float64(n)
}

func likenessParts(a, b string) (covered, n int) {
	n = max(len(a), len(b))
	if n == 0 {
		return 1, 1
	}
	p := 0
	for p < len(a) && p < len(b) && a[p] == b[p] {
		p++
	}
	q := 0
	for q < len(a)-p && q < len(b)-p && a[len(a)-1-q] == b[len(b)-1-q] {
		q++
	}
	return p + q, n
}

func pairUp(xs, ys []*entry, compatible func(x, y *entry) bool) (partner []int, ambiguous []bool) {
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
	phase := func(by func(e *entry) string, ok func(x, y *entry) bool) {
		index := map[string][]int{}
		for j, y := range ys {
			index[by(y)] = append(index[by(y)], j)
		}
		appendCandidates := func(dst []cand, i int) []cand {
			if partner[i] >= 0 {
				return dst
			}
			x := xs[i]
			for _, j := range index[by(x)] {
				y := ys[j]
				if used[j] || !ok(x, y) {
					continue
				}
				s := score(x, y)
				if atLeastHalf(s, x, y, max(len(x.leaves), len(y.leaves))) {
					dst = append(dst, cand{i, j, s})
				}
			}
			return dst
		}

		controls := controlList{entries: ys}
		var positions map[*entry]int
		uniqueWinner := func(x *entry) int {
			if len(index[by(x)]) <= 16 {
				return -1
			}
			matches := controls.matchingNonStringLeaf(x)
			if len(matches) != 1 {
				return -1
			}
			y := matches[0]
			if by(x) != by(y) || !ok(x, y) {
				return -1
			}
			s := score(x, y)
			maxWithoutLeaf := float64(len(x.leaves) - 1)
			if s <= maxWithoutLeaf+nearScores || !atLeastHalf(s, x, y, max(len(x.leaves), len(y.leaves))) {
				return -1
			}
			if positions == nil {
				positions = make(map[*entry]int, len(ys))
				for j, y := range ys {
					positions[y] = j
				}
			}
			return positions[y]
		}
		distinctWinners := func() ([]cand, bool) {
			claimed := make([]bool, len(ys))
			var winners, row []cand
			for i, x := range xs {
				if partner[i] >= 0 {
					continue
				}
				if j := uniqueWinner(x); j >= 0 && !used[j] && !claimed[j] {
					claimed[j] = true
					winners = append(winners, cand{i: i, j: j})
					continue
				}
				row = appendCandidates(row[:0], i)
				if len(row) == 0 {
					continue
				}
				best, second := row[0], -1.0
				for _, c := range row[1:] {
					if c.s > best.s {
						best, second = c, best.s
					} else {
						second = max(second, c.s)
					}
				}
				if claimed[best.j] || best.s <= second+nearScores {
					return nil, false
				}
				claimed[best.j] = true
				winners = append(winners, best)
			}
			return winners, true
		}
		if winners, ok := distinctWinners(); ok {
			for _, c := range winners {
				partner[c.i], used[c.j] = c.j, true
			}
			return
		}

		var cands []cand
		for i := range xs {
			cands = appendCandidates(cands, i)
		}
		sort.SliceStable(cands, func(a, b int) bool {
			ca, cb := cands[a], cands[b]
			return compareScores(ca.s, xs[ca.i], ys[ca.j], cb.s, xs[cb.i], ys[cb.j]) > 0
		})
		own := map[int][]cand{}
		for _, c := range cands {
			own[c.i] = append(own[c.i], c)
		}
		for _, c := range cands {
			if partner[c.i] >= 0 || used[c.j] {
				continue
			}
			partner[c.i] = c.j
			used[c.j] = true
			chosen := noiseOf(xs[c.i], ys[c.j])
			for _, d := range own[c.i] {
				if d.j != c.j && !used[d.j] && d.s > c.s-nearScores && noiseOf(xs[c.i], ys[d.j]) != chosen {
					ambiguous[c.i] = true
				}
			}
		}
	}
	phase(func(e *entry) string { return e.key }, func(x, y *entry) bool { return true })
	phase(func(e *entry) string { return e.group }, compatible)
	return partner, ambiguous
}

func noiseOf(x, y *entry) string {
	var leaves []string
	for leaf := range x.leaves {
		if _, ok := y.leaves[leaf]; ok && !sameLeaf(x, y, leaf) {
			leaves = append(leaves, leaf)
		}
	}
	sort.Strings(leaves)
	return strings.Join(leaves, "\n")
}

func (r *Report) learn(where string, a, c []*entry, compatible func(x, y *entry) bool) {
	r.learnWithPartners(where, a, c, compatible)
}

func (r *Report) learnWithPartners(where string, a, c []*entry, compatible func(x, y *entry) bool) ([]int, []bool) {
	partner, ambiguous := pairUp(a, c, compatible)
	unpaired, unclear, reorderedLists := 0, 0, 0
	type tmplJob struct {
		x      *entry
		leaf   string
		as, cs string
	}
	var largeJobs []tmplJob
	for i, x := range a {
		x.noise, x.reordered = nil, nil
		x.strNoise = nil
		switch {
		case partner[i] < 0:
			unpaired++
			continue
		case ambiguous[i] || x.shape != c[partner[i]].shape:
			unclear++
			continue
		}
		y := c[partner[i]]
		var reordered map[string]bool
		misalignedInto(x.value, y.value, "", &reordered)
		if len(reordered) > 0 {
			reorderedLists++
		}
		for leaf, v := range x.leaves {
			w, ok := y.leaves[leaf]
			if !ok || equalCanonical(v, w) || (len(reordered) > 0 && underAny(leaf, reordered)) {
				continue
			}
			if x.learnable != nil && !x.learnable(y, leaf) {
				continue
			}
			if x.noise == nil {
				x.noise = map[string]bool{}
			}
			x.noise[leaf] = true
			if as, ok := v.(string); ok {
				if cs, ok := w.(string); ok {
					if len(as)+len(cs) >= 4096 {
						largeJobs = append(largeJobs, tmplJob{x: x, leaf: leaf, as: as, cs: cs})
					} else if t := newTemplate(as, cs); t != nil {
						if x.strNoise == nil {
							x.strNoise = map[string]*template{}
						}
						x.strNoise[leaf] = t
					}
				}
			}
		}
		if len(r.overlaps) > 0 && len(x.noise) > 0 {
			x.reordered = listsInNewOrder(x.value, y.value, "")
		}
	}
	if len(largeJobs) == 1 {
		job := largeJobs[0]
		if t := newTemplate(job.as, job.cs); t != nil {
			if job.x.strNoise == nil {
				job.x.strNoise = map[string]*template{}
			}
			job.x.strNoise[job.leaf] = t
		}
	} else if len(largeJobs) > 1 {
		results := make([]*template, len(largeJobs))
		workers := min(runtime.GOMAXPROCS(0), len(largeJobs))
		var wg sync.WaitGroup
		ch := make(chan int, len(largeJobs))
		for idx := range largeJobs {
			ch <- idx
		}
		close(ch)
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				for idx := range ch {
					results[idx] = newTemplate(largeJobs[idx].as, largeJobs[idx].cs)
				}
			}()
		}
		wg.Wait()
		for idx, t := range results {
			if t != nil {
				job := largeJobs[idx]
				if job.x.strNoise == nil {
					job.x.strNoise = map[string]*template{}
				}
				job.x.strNoise[job.leaf] = t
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
	return partner, ambiguous
}

func misaligned(av, cv any, prefix string, out map[string]bool) {
	misalignedInto(av, cv, prefix, &out)
}

func misalignedInto(av, cv any, prefix string, out *map[string]bool) {
	switch a := av.(type) {
	case map[string]any:
		c, ok := cv.(map[string]any)
		if !ok {
			return
		}
		for k, v := range a {
			switch v.(type) {
			case map[string]any, []any:
				if w, ok := c[k]; ok {
					p := k
					if prefix != "" {
						p = prefix + "." + k
					}
					misalignedInto(v, w, p, out)
				}
			}
		}
	case []any:
		c, ok := cv.([]any)
		if !ok {
			return
		}
		if len(a) > 1 && len(a) == len(c) && reordered(a, c) {
			if *out == nil {
				*out = map[string]bool{}
			}
			(*out)[prefix] = true
			return
		}
		for i := range a {
			if i < len(c) {
				switch a[i].(type) {
				case map[string]any, []any:
					misalignedInto(a[i], c[i], prefix+bracketKey(i), out)
				}
			}
		}
	}
}

func listElement(v any) *entry {
	e := &entry{leaves: map[string]any{}}
	flatten(v, "", e.leaves)
	return e
}

func reordered(a, c []any) bool {
	control := controlList{values: c}
	for i, v := range a {
		if identicalValue(v, c[i]) {
			continue
		}
		x := listElement(v)
		current := control.at(i)
		target := score(x, current) + nearScores
		maxScore := float64(len(x.leaves))
		if target >= maxScore {
			continue
		}
		if !control.scanned {
			for j := range c {
				if j != i && score(x, control.at(j)) > target {
					return true
				}
			}
			control.scanned = true
			continue
		}
		candidates := control.entries
		if target >= maxScore-1 {
			candidates = control.matchingNonStringLeaf(x)
		}
		for _, y := range candidates {
			if y != current && score(x, y) > target {
				return true
			}
		}
	}
	return false
}

type listLeaf struct{ path, value string }

type controlList struct {
	values  []any
	entries []*entry
	scanned bool
	byLeaf  map[listLeaf][]*entry
}

func (l *controlList) at(i int) *entry {
	if l.entries == nil {
		l.entries = make([]*entry, len(l.values))
	}
	if l.entries[i] == nil {
		l.entries[i] = listElement(l.values[i])
	}
	return l.entries[i]
}

func (l *controlList) matchingNonStringLeaf(x *entry) []*entry {
	fewest := l.entries
	for path, v := range x.leaves {
		if _, ok := v.(string); ok {
			continue
		}
		if l.byLeaf == nil {
			l.indexLeaves()
		}
		if matches := l.byLeaf[listLeaf{path, canonical(v)}]; len(matches) < len(fewest) {
			fewest = matches
			if len(fewest) == 0 {
				return nil
			}
		}
	}
	return fewest
}

func (l *controlList) indexLeaves() {
	l.byLeaf = make(map[listLeaf][]*entry)
	for _, y := range l.entries {
		for p, v := range y.leaves {
			if _, ok := v.(string); ok {
				continue
			}
			k := listLeaf{p, canonical(v)}
			l.byLeaf[k] = append(l.byLeaf[k], y)
		}
	}
}

func underAny(leaf string, prefixes map[string]bool) bool {
	for p := range prefixes {
		if strings.HasPrefix(leaf, p+"[") {
			return true
		}
	}
	return false
}

func hasDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			return true
		}
	}
	return false
}

func isIDChars(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if !((b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-') {
			return false
		}
	}
	return true
}

func idLike(s string) bool {
	return len(s) >= 16 || (len(s) >= 6 && hasDigit(s))
}

func isRef(v any) bool {
	s, ok := v.(string)
	return ok && len(s) >= 6 && isIDChars(s) && (hasDigit(s) || len(s) >= 12)
}

func markIds(es []*entry) {
	maxSegLen := 0
	for _, e := range es {
		for _, seg := range e.path {
			if len(seg) > maxSegLen {
				maxSegLen = len(seg)
			}
		}
	}
	if maxSegLen == 0 {
		return
	}
	seen := map[string]bool{}
	for _, e := range es {
		for i, seg := range e.path {
			if seg != "" && (idLike(seg) || seen[seg]) {
				if e.ids == nil {
					e.ids = map[int]bool{}
				}
				e.ids[i] = true
			}
		}
		for leaf, v := range e.leaves {
			if s, ok := v.(string); ok && len(s) > 0 && len(s) <= maxSegLen && !strings.HasPrefix(leaf, "path/") {
				seen[s] = true
			}
		}
	}
}

func pathsCompatible(x, y *entry) bool {
	if len(x.path) != len(y.path) {
		return false
	}
	for i := range x.path {
		if x.path[i] != y.path[i] && !(x.ids[i] && y.ids[i]) {
			return false
		}
	}
	return true
}

type template struct {
	parts []part
	json  bool
}

var (
	wordByteTable [256]bool
	wildByteTable [256]bool
)

func init() {
	for c := 'a'; c <= 'z'; c++ {
		wordByteTable[c] = true
		wildByteTable[c] = true
	}
	for c := 'A'; c <= 'Z'; c++ {
		wordByteTable[c] = true
		wildByteTable[c] = true
	}
	for c := '0'; c <= '9'; c++ {
		wordByteTable[c] = true
		wildByteTable[c] = true
	}
	wordByteTable['_'] = true
	for _, c := range []byte{'_', '-', '+', '/', '=', '.', '~', '%', '$'} {
		wildByteTable[c] = true
	}
}

func isWordByte(b byte) bool {
	return wordByteTable[b]
}

func scanTokens(s string) []string {
	if s == "" {
		return nil
	}
	out := make([]string, 0, len(s)/3+1)
	for i := 0; i < len(s); {
		start := i
		word := wordByteTable[s[i]]
		i++
		for i < len(s) && wordByteTable[s[i]] == word {
			i++
		}
		out = append(out, s[start:i])
	}
	return out
}

func stringTokens(s string, structured bool) []string {
	if !structured {
		return scanTokens(s)
	}
	var out []string
	for i := 0; i < len(s); {
		start := i
		switch {
		case s[i] == '"':
			i++
			for i < len(s) {
				if s[i] == '\\' {
					i += 2
				} else if s[i] == '"' {
					i++
					break
				} else {
					i++
				}
			}
			out = append(out, scanTokens(s[start:i])...)
		case s[i] == '-' || (s[i] >= '0' && s[i] <= '9'):
			i++
			for i < len(s) && strings.ContainsRune("0123456789.eE+-", rune(s[i])) {
				i++
			}
			out = append(out, s[start:i])
		default:
			i++
			out = append(out, s[start:i])
		}
	}
	return out
}

func advanceJSONQuote(s string, quoted, escaped *bool) {
	for i := 0; i < len(s); i++ {
		switch {
		case *escaped:
			*escaped = false
		case *quoted && s[i] == '\\':
			*escaped = true
		case s[i] == '"':
			*quoted = !*quoted
		}
	}
}

func looksLikeJSON(s string) bool {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
		i++
	}
	if i == len(s) {
		return false
	}
	switch s[i] {
	case '{', '[', '"', 't', 'f', 'n', '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return true
	}
	return false
}

func isValidJSONString(s string) bool {
	return looksLikeJSON(s) && json.Valid([]byte(s))
}

func jsonNumber(s string) bool {
	if isSimpleJSONInt(s) {
		return true
	}
	return len(s) > 0 && (s[0] == '-' || (s[0] >= '0' && s[0] <= '9')) && json.Valid([]byte(s))
}

func isWildByte(b byte) bool {
	return wildByteTable[b]
}

func isWildChars(t string) bool {
	for i := 0; i < len(t); i++ {
		if !isWildByte(t[i]) {
			return false
		}
	}
	return true
}

func newTemplate(a, c string) *template {
	if _, ok := parseTime(a); ok {
		if _, ok := parseTime(c); ok {
			return nil
		}
	}
	structured := isValidJSONString(a) && isValidJSONString(c)
	if !structured && a != c && isASCII(a) && isASCII(c) {
		return newASCIITemplate(a, c, true)
	}
	ta, tc := fileTokens(a, structured), fileTokens(c, structured)
	if !structured && len(ta) <= 1 && len(tc) <= 1 && a != "" && c != "" {
		return nil
	}
	return templateFromTokensWithSource(a, ta, tc, structured)
}

func newFileTemplate(a, c string) *template {
	structured := isValidJSONString(a) && isValidJSONString(c)
	if !structured && a != c && isASCII(a) && isASCII(c) {
		return newASCIITemplate(a, c, false)
	}
	return templateFromTokensWithSource(a, fileTokens(a, structured), fileTokens(c, structured), structured)
}

func newASCIITemplate(a, c string, rejectSingleToken bool) *template {
	p := 0
	for p < len(a) && p < len(c) && a[p] == c[p] {
		p++
	}
	for p > 0 && ((p < len(a) && isWordByte(a[p-1]) == isWordByte(a[p])) || (p < len(c) && isWordByte(c[p-1]) == isWordByte(c[p]))) {
		p--
	}
	q := 0
	for q < len(a)-p && q < len(c)-p && a[len(a)-1-q] == c[len(c)-1-q] {
		q++
	}
	for q > 0 && ((len(a)-q > p && isWordByte(a[len(a)-q-1]) == isWordByte(a[len(a)-q])) || (len(c)-q > p && isWordByte(c[len(c)-q-1]) == isWordByte(c[len(c)-q]))) {
		q--
	}
	ma, mc := a[p:len(a)-q], c[p:len(c)-q]
	ta, tc := scanTokens(ma), scanTokens(mc)
	if rejectSingleToken && p == 0 && q == 0 && len(ta) <= 1 && len(tc) <= 1 && a != "" && c != "" {
		return nil
	}
	t := templateFromTokensWithSource(ma, ta, tc, false)
	if p == 0 && q == 0 {
		return t
	}
	parts := make([]part, 0, len(t.parts)+2)
	if p > 0 {
		parts = append(parts, part{lit: a[:p]})
	}
	for _, pt := range t.parts {
		if !pt.gap && len(parts) > 0 && !parts[len(parts)-1].gap {
			parts[len(parts)-1].lit += pt.lit
			parts[len(parts)-1].x = nil
		} else {
			parts = append(parts, pt)
		}
	}
	if q > 0 {
		if len(parts) > 0 && !parts[len(parts)-1].gap {
			parts[len(parts)-1].lit += a[len(a)-q:]
			parts[len(parts)-1].x = nil
		} else {
			parts = append(parts, part{lit: a[len(a)-q:]})
		}
	}
	t.parts = parts
	return t
}

func templateFromTokens(ta, tc []string, structured bool) *template {
	return templateFromTokensWithSource("", ta, tc, structured)
}

func templateFromTokensWithSource(rawA string, ta, tc []string, structured bool) *template {
	chunks := alignChunks(ta, tc)
	type chunkMeta struct {
		alignChunk
		wide   bool
		number bool
	}
	meta := make([]chunkMeta, len(chunks))
	var aq, ae, cq, ce bool
	for i, c := range chunks {
		num := structured && !aq && !cq && c.gap && (c.a1-c.a0 == 1) && (c.b1-c.b0 == 1) && jsonNumber(ta[c.a0]) && jsonNumber(tc[c.b0])
		meta[i] = chunkMeta{alignChunk: c, number: num}
		if structured {
			if c.gap {
				for _, token := range ta[c.a0:c.a1] {
					advanceJSONQuote(token, &aq, &ae)
				}
				for _, token := range tc[c.b0:c.b1] {
					advanceJSONQuote(token, &cq, &ce)
				}
			} else {
				for _, token := range ta[c.a0:c.a1] {
					advanceJSONQuote(token, &aq, &ae)
					advanceJSONQuote(token, &cq, &ce)
				}
			}
		}
	}
	merged := make([]chunkMeta, 0, len(meta))
	for i := 0; i < len(meta); i++ {
		if i+1 < len(meta) && len(merged) > 0 {
			prev := &merged[len(merged)-1]
			cur, next := meta[i], meta[i+1]
			if !cur.gap && cur.a1-cur.a0 == 1 && prev.gap && next.gap && !prev.number && !next.number {
				lit := ta[cur.a0]
				punct := len(lit) <= 2 && !isWordToken(lit) && isWildChars(lit)
				if punct || lit == " " {
					prev.wide = prev.wide || next.wide || lit == " "
					prev.a1 = next.a1
					prev.b1 = next.b1
					i++
					continue
				}
			}
		}
		merged = append(merged, meta[i])
	}
	compact := make([]part, 0, len(merged))
	byteOff := 0
	for _, mc := range merged {
		if !mc.gap {
			toks := ta[mc.a0:mc.a1]
			var lit string
			if rawA != "" {
				n := 0
				for _, tok := range toks {
					n += len(tok)
				}
				lit = rawA[byteOff : byteOff+n]
				byteOff += n
			} else if len(toks) == 1 {
				lit = toks[0]
			} else {
				lit = strings.Join(toks, "")
			}
			compact = append(compact, part{lit: lit, x: toks})
		} else {
			toks := ta[mc.a0:mc.a1]
			if rawA != "" {
				for _, tok := range toks {
					byteOff += len(tok)
				}
			}
			compact = append(compact, part{
				gap:    true,
				wide:   mc.wide,
				number: mc.number,
				x:      toks,
				y:      tc[mc.b0:mc.b1],
			})
		}
	}
	return &template{parts: compact, json: structured}
}

func (t *template) captures(s string) []string {
	if t.json && !isValidJSONString(s) {
		return nil
	}
	var out []string
	for i, p := range t.parts {
		if !p.gap {
			if !strings.HasPrefix(s, p.lit) {
				return nil
			}
			s = s[len(p.lit):]
			continue
		}
		n := len(s)
		if i+1 < len(t.parts) {
			n = strings.Index(s, t.parts[i+1].lit)
			if n < 0 {
				return nil
			}
		}
		v := s[:n]
		if !t.fits(p, v) {
			return nil
		}
		out = append(out, v)
		s = s[n:]
	}
	if s != "" {
		return nil
	}
	return out
}

func (t *template) fits(p part, v string) bool {
	if v == "" && len(p.x) > 0 && len(p.y) > 0 {
		return false
	}
	return fileWildCharsAllowSpace(v, p.wide) && (!p.number || jsonNumber(v))
}

func (t *template) accepts(b string) bool { return t.captures(b) != nil }

func tokensEqualString(toks []string, s string) bool {
	off := 0
	for _, tok := range toks {
		end := off + len(tok)
		if end > len(s) || s[off:end] != tok {
			return false
		}
		off = end
	}
	return off == len(s)
}

func (t *template) masked(a, b string) (string, string) {
	if strings.Contains(a, noiseValue) || strings.Contains(b, noiseValue) {
		return a, b
	}
	est := len(a)/3 + 1
	ta := make([]string, 0, est)
	gapOf := make([]int, 0, est)
	for i, p := range t.parts {
		g := -1
		if p.gap {
			g = i
		}
		toks := p.x
		if !p.gap && len(toks) == 0 && p.lit != "" {
			toks = fileTokens(p.lit, t.json)
		}
		for _, tok := range toks {
			ta = append(ta, tok)
			gapOf = append(gapOf, g)
		}
	}
	if !tokensEqualString(ta, a) || (t.json && !isValidJSONString(b)) {
		return noiseValue, b
	}
	tb := fileTokens(b, t.json)
	var am, bm maskedString
	am.Grow(len(a))
	bm.Grow(len(b))
	i := 0
	for _, c := range alignChunks(ta, tb) {
		if !c.gap {
			for k := c.a0; k < c.a1; k++ {
				if gapOf[i] >= 0 {
					am.noise()
					bm.noise()
				} else {
					am.lit(ta[k])
					bm.lit(ta[k])
				}
				i++
			}
			continue
		}
		px := ta[c.a0:c.a1]
		py := tb[c.b0:c.b1]
		g := -1
		if len(px) > 0 {
			g = gapOf[i]
			for k := range px {
				if gapOf[i+k] != g {
					g = -1
				}
			}
		}
		for k, tok := range px {
			if gapOf[i+k] >= 0 {
				am.noise()
			} else {
				am.lit(tok)
			}
		}
		i += len(px)
		if v := strings.Join(py, ""); g >= 0 && t.fits(t.parts[g], v) {
			bm.noise()
		} else {
			bm.lit(v)
		}
	}
	return am.String(), bm.String()
}

type maskedString struct {
	strings.Builder
	inNoise bool
}

func (m *maskedString) noise() {
	if !m.inNoise {
		m.WriteString(noiseValue)
		m.inNoise = true
	}
}

func (m *maskedString) lit(s string) {
	if s != "" {
		m.WriteString(s)
		m.inNoise = false
	}
}

const maxAlign = 1 << 20

type part struct {
	lit    string
	gap    bool
	wide   bool
	number bool
	x, y   []string
}

type alignChunk struct {
	gap    bool
	a0, a1 int
	b0, b1 int
}

type aligner struct {
	chunks []alignChunk
	budget *int
	lcs    []int32
}

func alignChunks(tx, ty []string) []alignChunk {
	al := aligner{chunks: make([]alignChunk, 0, 32)}
	al.alignInto(tx, ty, 0, 0)
	return al.chunks
}

const alignBudget = 1 << 24

func alignChunksWithin(tx, ty []string) []alignChunk {
	budget := alignBudget
	al := aligner{chunks: make([]alignChunk, 0, 32), budget: &budget}
	al.alignInto(tx, ty, 0, 0)
	return al.chunks
}

func (al *aligner) addLit(a0, a1, b0, b1 int) {
	if a0 == a1 {
		return
	}
	if n := len(al.chunks); n > 0 && !al.chunks[n-1].gap && al.chunks[n-1].a1 == a0 && al.chunks[n-1].b1 == b0 {
		al.chunks[n-1].a1 = a1
		al.chunks[n-1].b1 = b1
		return
	}
	al.chunks = append(al.chunks, alignChunk{gap: false, a0: a0, a1: a1, b0: b0, b1: b1})
}

func (al *aligner) addGap(a0, a1, b0, b1 int) {
	if a0 == a1 && b0 == b1 {
		return
	}
	if n := len(al.chunks); n > 0 && al.chunks[n-1].gap {
		al.chunks[n-1].a1 = a1
		al.chunks[n-1].b1 = b1
		return
	}
	al.chunks = append(al.chunks, alignChunk{gap: true, a0: a0, a1: a1, b0: b0, b1: b1})
}

func (al *aligner) alignInto(ta, tc []string, aOff, bOff int) {
	p := 0
	for p < len(ta) && p < len(tc) && ta[p] == tc[p] {
		p++
	}
	q := 0
	for q < len(ta)-p && q < len(tc)-p && ta[len(ta)-1-q] == tc[len(tc)-1-q] {
		q++
	}
	al.addLit(aOff, aOff+p, bOff, bOff+p)
	ma, mc := ta[p:len(ta)-q], tc[p:len(tc)-q]
	maOff, mcOff := aOff+p, bOff+p
	switch {
	case len(ma) == 0 && len(mc) == 0:
	case len(ma) == 0 || len(mc) == 0:
		al.addGap(maOff, maOff+len(ma), mcOff, mcOff+len(mc))
	case al.budget != nil && *al.budget < min(len(ma)*len(mc), len(ma)+len(mc)):
		al.resync(ma, mc, maOff, mcOff)
	case len(ma)*len(mc) <= maxAlign && (al.budget == nil || *al.budget >= len(ma)*len(mc)):
		if al.budget != nil {
			*al.budget -= len(ma) * len(mc)
		}
		rows, cols := len(ma)+1, len(mc)+1
		need := rows * cols
		if cap(al.lcs) < need {
			al.lcs = make([]int32, need)
		} else {
			al.lcs = al.lcs[:need]
		}
		lcs := al.lcs
		clear(lcs[len(ma)*cols:])
		for i := len(ma) - 1; i >= 0; i-- {
			curRow := lcs[i*cols : (i+1)*cols]
			nextRow := lcs[(i+1)*cols : (i+2)*cols]
			curRow[len(mc)] = 0
			ai := ma[i]
			for j := len(mc) - 1; j >= 0; j-- {
				if ai == mc[j] {
					curRow[j] = nextRow[j+1] + 1
				} else {
					down := nextRow[j]
					right := curRow[j+1]
					if down >= right {
						curRow[j] = down
					} else {
						curRow[j] = right
					}
				}
			}
		}
		i, j := 0, 0
		for i < len(ma) || j < len(mc) {
			switch {
			case i < len(ma) && j < len(mc) && ma[i] == mc[j]:
				al.addLit(maOff+i, maOff+i+1, mcOff+j, mcOff+j+1)
				i++
				j++
			case j >= len(mc) || (i < len(ma) && lcs[(i+1)*cols+j] >= lcs[i*cols+j+1]):
				al.addGap(maOff+i, maOff+i+1, mcOff+j, mcOff+j)
				i++
			default:
				al.addGap(maOff+i, maOff+i, mcOff+j, mcOff+j+1)
				j++
			}
		}
	default:
		if al.budget != nil {
			*al.budget -= len(ma) + len(mc)
		}
		anchors := uniqueAnchors(ma, mc)
		if len(anchors) == 0 {
			al.resync(ma, mc, maOff, mcOff)
			break
		}
		pi, pj := 0, 0
		for _, an := range anchors {
			al.alignInto(ma[pi:an[0]], mc[pj:an[1]], maOff+pi, mcOff+pj)
			al.addLit(maOff+an[0], maOff+an[0]+1, mcOff+an[1], mcOff+an[1]+1)
			pi, pj = an[0]+1, an[1]+1
		}
		al.alignInto(ma[pi:], mc[pj:], maOff+pi, mcOff+pj)
	}
	al.addLit(aOff+len(ta)-q, aOff+len(ta), bOff+len(tc)-q, bOff+len(tc))
}

func (al *aligner) resync(ma, mc []string, maOff, mcOff int) {
	const window, confirm = 32, 4
	agree := func(i, j int) bool {
		for k := 0; k < confirm; k++ {
			if i+k >= len(ma) || j+k >= len(mc) {
				return i+k >= len(ma) && j+k >= len(mc)
			}
			if ma[i+k] != mc[j+k] {
				return false
			}
		}
		return true
	}
	i, j := 0, 0
	for i < len(ma) && j < len(mc) {
		if ma[i] == mc[j] {
			al.addLit(maOff+i, maOff+i+1, mcOff+j, mcOff+j+1)
			i++
			j++
			continue
		}
		di, dj := -1, -1
	search:
		for d := 1; d <= window; d++ {
			for k := 0; k <= 2*d; k++ {
				si := d/2 + (k+1)/2*(1-2*(k%2))
				sj := d - si
				if si >= 0 && sj >= 0 && i+si <= len(ma) && j+sj <= len(mc) && agree(i+si, j+sj) {
					di, dj = si, sj
					break search
				}
			}
		}
		if di < 0 {
			break
		}
		al.addGap(maOff+i, maOff+i+di, mcOff+j, mcOff+j+dj)
		i, j = i+di, j+dj
	}
	if i < len(ma) || j < len(mc) {
		al.addGap(maOff+i, maOff+len(ma), mcOff+j, mcOff+len(mc))
	}
}

func uniqueAnchors(ma, mc []string) [][2]int {
	capHint := len(mc)
	if capHint > 256 {
		const sample = 64
		seen := make(map[string]struct{}, sample)
		step := len(mc) / sample
		for k := range sample {
			seen[mc[k*step]] = struct{}{}
		}
		switch {
		case len(seen) == sample:
			capHint = len(mc)
		case len(seen)*4 >= sample*3:
			capHint = len(mc) / 4
		default:
			capHint = max(len(seen)*4, 64)
		}
	}
	posC := make(map[string]int, capHint)
	uniqueInC := 0
	for j, t := range mc {
		if v, exists := posC[t]; !exists {
			posC[t] = j
			uniqueInC++
		} else if v != -1 {
			posC[t] = -1
			uniqueInC--
		}
	}
	if uniqueInC == 0 {
		return nil
	}
	var pairs [][2]int
	hasDupA := false
	for i, t := range ma {
		v, ok := posC[t]
		if !ok || v == -1 {
			continue
		}
		if v >= 0 {
			pairs = append(pairs, [2]int{i, v})
			posC[t] = -(len(pairs) + 1)
		} else {
			pairs[-(v + 2)][0] = -1
			posC[t] = -1
			hasDupA = true
		}
	}
	if hasDupA {
		w := 0
		for _, pr := range pairs {
			if pr[0] >= 0 {
				pairs[w] = pr
				w++
			}
		}
		pairs = pairs[:w]
	}
	if len(pairs) == 0 {
		return nil
	}
	var tails []int
	prev := make([]int, len(pairs))
	for k, pr := range pairs {
		lo, hi := 0, len(tails)
		for lo < hi {
			mid := (lo + hi) / 2
			if pairs[tails[mid]][1] < pr[1] {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		prev[k] = -1
		if lo > 0 {
			prev[k] = tails[lo-1]
		}
		if lo == len(tails) {
			tails = append(tails, k)
		} else {
			tails[lo] = k
		}
	}
	if len(tails) == 0 {
		return nil
	}
	out := make([][2]int, len(tails))
	for k, i := len(tails)-1, tails[len(tails)-1]; i >= 0; k, i = k-1, prev[i] {
		out[k] = pairs[i]
	}
	return out
}

func isWordToken(t string) bool {
	for _, r := range t {
		if !(r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
			return false
		}
	}
	return t != ""
}

func kindOf(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "bool"
	case string:
		return "string"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	default:
		return "number"
	}
}

func ignorable(x, y *entry, leaf string, av, bv any) bool {
	if !x.noise[leaf] || kindOf(av) != kindOf(bv) {
		return false
	}
	if strings.HasPrefix(leaf, "path/") {
		i, _ := strconv.Atoi(strings.TrimPrefix(leaf, "path/"))
		return !x.ids[i] || y.ids[i]
	}
	as, _ := av.(string)
	bs, isString := bv.(string)
	if !isString {
		return true
	}
	if t := x.strNoise[leaf]; t != nil {
		return t.accepts(bs)
	}
	if _, ok := parseTime(as); ok {
		_, ok := parseTime(bs)
		return ok
	}
	return bs != "" && (!idLike(as) || idLike(bs) || isRef(bs))
}

var timeLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999Z",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04:05.999999999-07",
}

func parseTime(s string) (time.Time, bool) {
	if len(s) < 10 || len(s) > 40 || s[0] < '0' || s[0] > '9' {
		return time.Time{}, false
	}
	for _, layout := range timeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func equalCanonicalEntry(x, y *entry) bool {
	return identicalObject(x.value, y.value) || x.canonical() == y.canonical()
}

func sameUnderNoise(x, y *entry) bool {
	if len(x.noise) == 0 {
		return equalCanonicalEntry(x, y)
	}
	if len(x.leaves) != len(y.leaves) {
		return false
	}
	for p, av := range x.leaves {
		bv, bok := y.leaves[p]
		if !bok {
			return false
		}
		if !equalCanonical(av, bv) && !ignorable(x, y, p, av, bv) {
			return false
		}
	}
	return true
}

type sameIndex struct {
	ys     []*entry
	exact  map[uint64][]int
	masked map[string]map[uint64][]int
}

func newSameIndex(ys []*entry) *sameIndex {
	return &sameIndex{ys: ys}
}

func (s *sameIndex) exactOf(x *entry) []int {
	if s.exact == nil {
		s.exact = make(map[uint64][]int, len(s.ys))
		for j, y := range s.ys {
			h := hashCanonical(y.value)
			s.exact[h] = append(s.exact[h], j)
		}
	}
	bucket := s.exact[hashCanonical(x.value)]
	if len(bucket) == 0 {
		return nil
	}
	if len(bucket) == 1 {
		if equalCanonicalEntry(x, s.ys[bucket[0]]) {
			return bucket
		}
		return nil
	}
	var out []int
	allMatch := true
	for _, j := range bucket {
		if equalCanonicalEntry(x, s.ys[j]) {
			out = append(out, j)
		} else {
			allMatch = false
		}
	}
	if allMatch {
		return bucket
	}
	return out
}

func (s *sameIndex) of(x *entry) []int {
	alike := s.alike(x)
	if !slices.ContainsFunc(alike, func(j int) bool { return s.ys[j].turn != x.turn }) {
		return alike
	}
	var out []int
	for _, j := range alike {
		if s.ys[j].turn == x.turn {
			out = append(out, j)
		}
	}
	return out
}

func (s *sameIndex) alike(x *entry) []int {
	if len(x.noise) == 0 {
		return s.exactOf(x)
	}
	sig := noiseSignature(x.noise)
	if s.masked == nil {
		s.masked = map[string]map[uint64][]int{}
	}
	index, ok := s.masked[sig]
	if !ok {
		index = make(map[uint64][]int, len(s.ys))
		for j, y := range s.ys {
			k := maskedHash(y, x.noise)
			index[k] = append(index[k], j)
		}
		s.masked[sig] = index
	}
	var out []int
	for _, j := range index[maskedHash(x, x.noise)] {
		if sameUnderNoise(x, s.ys[j]) {
			out = append(out, j)
		}
	}
	return out
}

func noiseSignature(noisy map[string]bool) string {
	if len(noisy) == 0 {
		return ""
	}
	var stackKeys [8]string
	var keys []string
	if len(noisy) <= len(stackKeys) {
		keys = stackKeys[:0]
	} else {
		keys = make([]string, 0, len(noisy))
	}
	for k := range noisy {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	var qbuf [128]byte
	for _, leaf := range keys {
		b.Write(strconv.AppendQuote(qbuf[:0], leaf))
	}
	return b.String()
}

const maskedNoisyTag uint64 = 0x9e3779b97f4a7c15

func maskedHash(e *entry, noisy map[string]bool) uint64 {
	var sum uint64
	for p, v := range e.leaves {
		kh := hashTagString('K', p)
		var vh uint64
		if noisy[p] {
			vh = maskedNoisyTag
		} else {
			vh = hashCanonical(v)
		}
		sum += mix64(kh ^ mix64(vh))
	}
	return sum ^ uint64(len(e.leaves))*0x517cc1b727220a95
}

func differingLeaves(x, y *entry) []Field {
	var out []Field
	for p, av := range x.leaves {
		bv, bok := y.leaves[p]
		if bok && (equalCanonical(av, bv) || ignorable(x, y, p, av, bv)) {
			continue
		}
		out = append(out, Field{Path: p, A: av, B: bv})
	}
	for p, bv := range y.leaves {
		if _, aok := x.leaves[p]; !aok {
			out = append(out, Field{Path: p, A: nil, B: bv})
		}
	}
	if len(out) > 1 {
		sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	}
	return out
}

func reportedFields(x, y *entry) []Field {
	out := maskedFields(x, y)
	for i, f := range out {
		out[i] = withText(f)
	}
	return out
}

func maskedFields(x, y *entry) []Field {
	out := differingLeaves(x, y)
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

func (r *Report) noiseNames(name func(e *entry, leaf string) string, entries []*entry) {
	seen := map[string]bool{}
	for _, n := range r.Noise {
		seen[n] = true
	}
	for _, e := range entries {
		for leaf := range e.noise {
			n := name(e, generalize(leaf))
			if !seen[n] {
				seen[n] = true
				r.Noise = append(r.Noise, n)
			}
		}
	}
}

func itemWhere(e *entry) string {
	segs := make([]string, len(e.path))
	for i, s := range e.path {
		segs[i] = s
		if e.ids[i] {
			segs[i] = "*"
		}
	}
	where := ruleKey(e.value)
	if e.where != "" {
		where = e.where
	}
	if len(segs) > 0 {
		where = strings.TrimSpace(where + " " + strings.Join(segs, "/"))
	}
	return where
}

func sortedEntries(es []*entry) []*entry {
	sort.SliceStable(es, func(i, j int) bool { return es[i].key < es[j].key })
	return es
}
