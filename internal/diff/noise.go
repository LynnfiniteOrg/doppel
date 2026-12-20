package diff

import (
	"encoding/json"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"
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
	return identicalValue(x.leaves[leaf], y.leaves[leaf]) || x.leafJSON(leaf) == y.leafJSON(leaf)
}

func (e *entry) sortedPaths() []string {
	if e.paths == nil {
		e.paths = sortedKeys(e.leaves)
	}
	return e.paths
}

func newEntry(key, group string, value map[string]any) *entry {
	e := &entry{key: key, group: group, value: value, leaves: map[string]any{}, ids: map[int]bool{}}
	flatten(value, "", e.leaves)
	if p, ok := value["path"].(string); ok {
		e.path = strings.Split(p, "/")
	}
	return e
}

func score(x, y *entry) float64 {
	equal, partial := 0, 0.0
	for _, k := range x.sortedPaths() {
		w, ok := y.leaves[k]
		if !ok {
			continue
		}
		if sameLeaf(x, y, k) {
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
	partner, ambiguous := pairUp(a, c, compatible)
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
			if !ok || sameLeaf(x, y, leaf) || underAny(leaf, reordered) {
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

func misaligned(av, cv any, prefix string, out map[string]bool) {
	switch a := av.(type) {
	case map[string]any:
		c, ok := cv.(map[string]any)
		if !ok {
			return
		}
		for k, v := range a {
			if w, ok := c[k]; ok {
				p := k
				if prefix != "" {
					p = prefix + "." + k
				}
				misaligned(v, w, p, out)
			}
		}
	case []any:
		c, ok := cv.([]any)
		if !ok {
			return
		}
		if len(a) > 1 && len(a) == len(c) && reordered(a, c) {
			out[prefix] = true
			return
		}
		for i := range a {
			if i < len(c) {
				misaligned(a[i], c[i], prefix+"["+strconv.Itoa(i)+"]", out)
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
		if matches := l.byLeaf[listLeaf{path, x.leafJSON(path)}]; len(matches) < len(fewest) {
			fewest = matches
		}
	}
	return fewest
}

func (l *controlList) indexLeaves() {
	l.byLeaf = make(map[listLeaf][]*entry)
	for _, y := range l.entries {
		for p := range y.leaves {
			k := listLeaf{p, y.leafJSON(p)}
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
	seen := map[string]bool{}
	for _, e := range es {
		for i, seg := range e.path {
			if seg != "" && (idLike(seg) || seen[seg]) {
				e.ids[i] = true
			}
		}
		for leaf, v := range e.leaves {
			if s, ok := v.(string); ok && !strings.HasPrefix(leaf, "path/") {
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

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func scanTokens(s string) []string {
	if s == "" {
		return nil
	}
	out := make([]string, 0, min(len(s)/6+1, 256))
	for i := 0; i < len(s); {
		start := i
		word := isWordByte(s[i])
		i++
		for i < len(s) && isWordByte(s[i]) == word {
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

func jsonNumber(s string) bool {
	return len(s) > 0 && (s[0] == '-' || (s[0] >= '0' && s[0] <= '9')) && json.Valid([]byte(s))
}

func isWildChars(t string) bool {
	for _, r := range t {
		if !(r == '_' || r == '-' || r == '+' || r == '/' || r == '=' || r == '.' || r == '~' || r == '%' || r == '$' ||
			(r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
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
	structured := json.Valid([]byte(a)) && json.Valid([]byte(c))
	ta, tc := fileTokens(a, structured), fileTokens(c, structured)
	if !structured && len(ta) <= 1 && len(tc) <= 1 && a != "" && c != "" {
		return nil
	}
	return templateFromTokens(ta, tc, structured)
}

func templateFromTokens(ta, tc []string, structured bool) *template {
	parts := alignTokens(ta, tc)
	var aq, ae, cq, ce bool
	for i := range parts {
		p := &parts[i]
		p.number = structured && !aq && !cq && p.gap && len(p.x) == 1 && len(p.y) == 1 && jsonNumber(p.x[0]) && jsonNumber(p.y[0])
		if structured {
			if p.gap {
				for _, token := range p.x {
					advanceJSONQuote(token, &aq, &ae)
				}
				for _, token := range p.y {
					advanceJSONQuote(token, &cq, &ce)
				}
			} else {
				advanceJSONQuote(p.lit, &aq, &ae)
				advanceJSONQuote(p.lit, &cq, &ce)
			}
		}
	}
	merged := make([]part, 0, len(parts))
	for i := 0; i < len(parts); i++ {
		if i+1 < len(parts) && len(merged) > 0 {
			prev := &merged[len(merged)-1]
			cur, next := parts[i], parts[i+1]
			lit := cur.lit
			punct := len(lit) <= 2 && !isWordToken(lit) && isWildChars(lit)
			if !cur.gap && prev.gap && next.gap && !prev.number && !next.number && (punct || lit == " ") {
				prev.wide = prev.wide || next.wide || lit == " "
				prev.x = append(append(prev.x, lit), next.x...)
				prev.y = append(append(prev.y, lit), next.y...)
				i++
				continue
			}
		}
		p := parts[i]
		if p.gap {
			p.x = append([]string(nil), p.x...)
			p.y = append([]string(nil), p.y...)
		}
		merged = append(merged, p)
	}
	parts = merged
	compact := make([]part, 0, min(len(parts), 64))
	for _, p := range parts {
		if !p.gap && len(compact) > 0 && !compact[len(compact)-1].gap {
			compact[len(compact)-1].x = append(compact[len(compact)-1].x, p.lit)
		} else {
			if !p.gap {
				p.x = []string{p.lit}
			}
			compact = append(compact, p)
		}
	}
	for i := range compact {
		if !compact[i].gap {
			compact[i].lit = strings.Join(compact[i].x, "")
		}
	}
	return &template{parts: compact, json: structured}
}

func (t *template) captures(s string) []string {
	if t.json && !json.Valid([]byte(s)) {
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
	chars := v
	if p.wide {
		chars = strings.ReplaceAll(chars, " ", "")
	}
	return fileWildChars(chars) && (!p.number || jsonNumber(v))
}

func (t *template) accepts(b string) bool { return t.captures(b) != nil }

func (t *template) masked(a, b string) (string, string) {
	if strings.Contains(a, noiseValue) || strings.Contains(b, noiseValue) {
		return a, b
	}
	var ta []string
	var gapOf []int
	for i, p := range t.parts {
		g := -1
		if p.gap {
			g = i
		}
		for _, tok := range p.x {
			ta = append(ta, tok)
			gapOf = append(gapOf, g)
		}
	}
	if strings.Join(ta, "") != a || (t.json && !json.Valid([]byte(b))) {
		return noiseValue, b
	}
	var am, bm maskedString
	i := 0
	for _, p := range alignTokens(ta, fileTokens(b, t.json)) {
		if !p.gap {
			if gapOf[i] >= 0 {
				am.noise()
				bm.noise()
			} else {
				am.lit(p.lit)
				bm.lit(p.lit)
			}
			i++
			continue
		}
		g := -1
		if len(p.x) > 0 {
			g = gapOf[i]
			for k := range p.x {
				if gapOf[i+k] != g {
					g = -1
				}
			}
		}
		for k, tok := range p.x {
			if gapOf[i+k] >= 0 {
				am.noise()
			} else {
				am.lit(tok)
			}
		}
		i += len(p.x)
		if v := strings.Join(p.y, ""); g >= 0 && t.fits(t.parts[g], v) {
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

func alignTokens(tx, ty []string) []part {
	parts := make([]part, 0, min(min(len(tx), len(ty))+16, 256))
	alignInto(&parts, tx, ty, nil)
	return parts
}

const alignBudget = 1 << 24

func alignTokensWithin(tx, ty []string) []part {
	parts := make([]part, 0, min(min(len(tx), len(ty))+16, 256))
	budget := alignBudget
	alignInto(&parts, tx, ty, &budget)
	return parts
}

func addGap(parts *[]part, x, y []string) {
	if n := len(*parts); n > 0 && (*parts)[n-1].gap {
		last := &(*parts)[n-1]
		last.x = append(last.x, x...)
		last.y = append(last.y, y...)
		return
	}
	*parts = append(*parts, part{gap: true, x: append([]string{}, x...), y: append([]string{}, y...)})
}

func addLiterals(parts *[]part, ts []string) {
	for _, t := range ts {
		*parts = append(*parts, part{lit: t})
	}
}

func alignInto(parts *[]part, ta, tc []string, budget *int) {
	p := 0
	for p < len(ta) && p < len(tc) && ta[p] == tc[p] {
		p++
	}
	q := 0
	for q < len(ta)-p && q < len(tc)-p && ta[len(ta)-1-q] == tc[len(tc)-1-q] {
		q++
	}
	addLiterals(parts, ta[:p])
	ma, mc := ta[p:len(ta)-q], tc[p:len(tc)-q]
	switch {
	case len(ma) == 0 && len(mc) == 0:
	case len(ma) == 0 || len(mc) == 0:
		addGap(parts, ma, mc)
	case budget != nil && *budget < min(len(ma)*len(mc), len(ma)+len(mc)):
		resync(parts, ma, mc)
	case len(ma)*len(mc) <= maxAlign && (budget == nil || *budget >= len(ma)*len(mc)):
		if budget != nil {
			*budget -= len(ma) * len(mc)
		}
		lcs := make([][]int32, len(ma)+1)
		for i := range lcs {
			lcs[i] = make([]int32, len(mc)+1)
		}
		for i := len(ma) - 1; i >= 0; i-- {
			for j := len(mc) - 1; j >= 0; j-- {
				if ma[i] == mc[j] {
					lcs[i][j] = lcs[i+1][j+1] + 1
				} else {
					lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
				}
			}
		}
		i, j := 0, 0
		for i < len(ma) || j < len(mc) {
			switch {
			case i < len(ma) && j < len(mc) && ma[i] == mc[j]:
				addLiterals(parts, ma[i:i+1])
				i++
				j++
			case j >= len(mc) || (i < len(ma) && lcs[i+1][j] >= lcs[i][j+1]):
				addGap(parts, ma[i:i+1], nil)
				i++
			default:
				addGap(parts, nil, mc[j:j+1])
				j++
			}
		}
	default:
		if budget != nil {
			*budget -= len(ma) + len(mc)
		}
		anchors := uniqueAnchors(ma, mc)
		if len(anchors) == 0 {
			resync(parts, ma, mc)
			break
		}
		pi, pj := 0, 0
		for _, an := range anchors {
			alignInto(parts, ma[pi:an[0]], mc[pj:an[1]], budget)
			addLiterals(parts, ma[an[0]:an[0]+1])
			pi, pj = an[0]+1, an[1]+1
		}
		alignInto(parts, ma[pi:], mc[pj:], budget)
	}
	addLiterals(parts, ta[len(ta)-q:])
}

func resync(parts *[]part, ma, mc []string) {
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
			addLiterals(parts, ma[i:i+1])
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
		addGap(parts, ma[i:i+di], mc[j:j+dj])
		i, j = i+di, j+dj
	}
	if i < len(ma) || j < len(mc) {
		addGap(parts, ma[i:], mc[j:])
	}
}

func uniqueAnchors(ma, mc []string) [][2]int {
	count := func(ts []string) map[string]int {
		m := map[string]int{}
		for _, t := range ts {
			m[t]++
		}
		return m
	}
	ca, cc := count(ma), count(mc)
	posC := map[string]int{}
	for j, t := range mc {
		if cc[t] == 1 {
			posC[t] = j
		}
	}
	var pairs [][2]int
	for i, t := range ma {
		if ca[t] == 1 {
			if j, ok := posC[t]; ok {
				pairs = append(pairs, [2]int{i, j})
			}
		}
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

func sameUnderNoise(x, y *entry) bool {
	if len(x.noise) == 0 {
		return x.canonical() == y.canonical()
	}
	return len(differingLeaves(x, y)) == 0
}

type sameIndex struct {
	ys     []*entry
	exact  map[string][]int
	masked map[string]map[string][]int
}

func newSameIndex(ys []*entry) *sameIndex {
	s := &sameIndex{ys: ys, exact: map[string][]int{}, masked: map[string]map[string][]int{}}
	for j, y := range ys {
		s.exact[y.canonical()] = append(s.exact[y.canonical()], j)
	}
	return s
}

func (s *sameIndex) of(x *entry) []int {
	if len(x.noise) == 0 {
		return s.exact[x.canonical()]
	}
	sig := noiseSignature(x.noise)
	index, ok := s.masked[sig]
	if !ok {
		index = map[string][]int{}
		for j, y := range s.ys {
			k := maskedKey(y, x.noise)
			index[k] = append(index[k], j)
		}
		s.masked[sig] = index
	}
	var out []int
	for _, j := range index[maskedKey(x, x.noise)] {
		if sameUnderNoise(x, s.ys[j]) {
			out = append(out, j)
		}
	}
	return out
}

func noiseSignature(noisy map[string]bool) string {
	var b strings.Builder
	for _, leaf := range sortedKeys(noisy) {
		b.WriteString(strconv.Quote(leaf))
	}
	return b.String()
}

func maskedKey(e *entry, noisy map[string]bool) string {
	var b strings.Builder
	for _, p := range e.sortedPaths() {
		b.WriteString(strconv.Quote(p))
		if noisy[p] {
			b.WriteString(" *\n")
		} else {
			b.WriteString(" " + e.leafJSON(p) + "\n")
		}
	}
	return b.String()
}

func differingLeaves(x, y *entry) []Field {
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
		if aok && bok && (sameLeaf(x, y, p) || ignorable(x, y, p, av, bv)) {
			continue
		}
		out = append(out, Field{Path: p, A: av, B: bv})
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
