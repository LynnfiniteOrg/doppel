package diff

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type arrival struct {
	span   *record.Span
	sender string
}

func arrivalsOf(calls []record.Call, senders []string) []arrival {
	out := make([]arrival, len(calls))
	for i, c := range calls {
		out[i] = arrival{c.Span, senders[i]}
	}
	return out
}

func metaArrivals(metas []responseMeta, arrivals []arrival) []arrival {
	out := make([]arrival, len(metas))
	for i, m := range metas {
		out[i] = arrivals[m.call]
	}
	return out
}

func allTimed(calls []record.Call) bool {
	return !slices.ContainsFunc(calls, func(c record.Call) bool { return c.Span == nil })
}

func setArrivals(entries []*entry, arrivals []arrival) {
	if len(entries) != len(arrivals) {
		return
	}
	for i, e := range entries {
		e.arrival = arrivals[i]
	}
}

func sendersOf(a, b []record.Call) ([]string, []string) {
	out := [2][]string{make([]string, len(a)), make([]string, len(b))}
	groups := map[string]*[2][]int{}
	for side, calls := range [2][]record.Call{a, b} {
		for i, c := range calls {
			if c.Traffic == nil {
				continue
			}
			id := c.Method + " " + c.Traffic.Path + "?" + c.Traffic.Query
			if groups[id] == nil {
				groups[id] = &[2][]int{}
			}
			groups[id][side] = append(groups[id][side], i)
		}
	}
	ranks := [2]map[string]int{credentialRanks(a), credentialRanks(b)}
	for _, g := range groups {
		if len(g[0]) < 2 && len(g[1]) < 2 {
			continue
		}
		names := map[string]bool{}
		for side, calls := range [2][]record.Call{a, b} {
			for _, i := range g[side] {
				for name := range calls[i].Traffic.Headers {
					names[name] = true
				}
			}
		}
		for _, name := range sortedKeys(names) {
			values := [2][]string{}
			for side, calls := range [2][]record.Call{a, b} {
				for _, i := range g[side] {
					values[side] = append(values[side], strings.Join(calls[i].Traffic.Headers.Values(name), "\n"))
				}
			}
			if !sameValues(values[0], values[1]) {
				if !isCredential(name) {
					continue
				}
				for side := range values {
					for k, v := range values[side] {
						values[side][k] = fmt.Sprint(ranks[side][name+"\n"+v])
					}
				}
			}
			for side := range values {
				for k, i := range g[side] {
					out[side][i] += name + ": " + values[side][k] + "\n"
				}
			}
		}
	}
	return out[0], out[1]
}

func isCredential(name string) bool { return name == "Authorization" || name == "Cookie" }

func sameValues(a, b []string) bool {
	seen := map[string]bool{}
	for _, v := range a {
		seen[v] = true
	}
	for _, v := range b {
		if !seen[v] {
			return false
		}
	}
	other := map[string]bool{}
	for _, v := range b {
		other[v] = true
	}
	return len(seen) == len(other)
}

func credentialRanks(calls []record.Call) map[string]int {
	if !allTimed(calls) {
		return nil
	}
	ranks, next := map[string]int{}, map[string]int{}
	for _, c := range slices.SortedStableFunc(slices.Values(calls), func(x, y record.Call) int { return x.Span.Start - y.Span.Start }) {
		if c.Traffic == nil {
			continue
		}
		for _, name := range []string{"Authorization", "Cookie"} {
			v := strings.Join(c.Traffic.Headers.Values(name), "\n")
			if v == "" || ranks[name+"\n"+v] != 0 {
				continue
			}
			next[name]++
			ranks[name+"\n"+v] = next[name]
		}
	}
	return ranks
}

func byStart(entries []*entry) []int {
	order := make([]int, len(entries))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(i, j int) int { return entries[i].span.Start - entries[j].span.Start })
	return order
}

func anyOverlap(entries []*entry) bool {
	finish := -1
	for _, i := range byStart(entries) {
		e := entries[i]
		if e.span.Start < finish {
			return true
		}
		finish = max(finish, e.span.Finish)
	}
	return false
}

type overlapNode struct {
	x, y  int
	rank  int
	alike *alikePairs
}

type alikePairs struct{ xs, ys []int }

func (n overlapNode) pick(left, right *pending, settled bool) (x, y int, ok bool) {
	if n.alike == nil {
		return n.x, n.y, left.ready(n.x) && right.ready(n.y)
	}
	x, y = left.firstReady(n.alike.xs), right.firstReady(n.alike.ys)
	return x, y, x >= 0 && y >= 0 && (!settled || left.finishesFirst(x, n.alike.xs) && right.finishesFirst(y, n.alike.ys))
}

func (n overlapNode) take(x, y int) {
	if n.alike != nil {
		n.alike.xs = slices.DeleteFunc(n.alike.xs, func(i int) bool { return i == x })
		n.alike.ys = slices.DeleteFunc(n.alike.ys, func(j int) bool { return j == y })
	}
}

type pending struct {
	entries  []*entry
	sent     []bool
	previous []int
	byFinish []int
}

func newPending(entries []*entry) *pending {
	p := &pending{entries: entries, sent: make([]bool, len(entries)), previous: make([]int, len(entries)), byFinish: make([]int, len(entries))}
	last := map[*record.Span]int{}
	for i, e := range entries {
		p.byFinish[i], p.previous[i] = i, -1
		if j, ok := last[e.span]; ok {
			p.previous[i] = j
		}
		last[e.span] = i
	}
	slices.SortStableFunc(p.byFinish, func(i, j int) int { return entries[i].span.Finish - entries[j].span.Finish })
	return p
}

func (p *pending) ready(i int) bool {
	if i < 0 {
		return true
	}
	if j := p.previous[i]; j >= 0 && !p.sent[j] {
		return false
	}
	return p.entries[p.byFinish[0]].span.Finish >= p.entries[i].span.Start
}

func (p *pending) firstReady(candidates []int) int {
	best := -1
	for _, i := range candidates {
		if (best < 0 || p.entries[i].span.Finish < p.entries[best].span.Finish) && p.ready(i) {
			best = i
		}
	}
	return best
}

func (p *pending) finishesFirst(i int, among []int) bool {
	return !slices.ContainsFunc(among, func(j int) bool { return p.entries[j].span.Finish < p.entries[i].span.Finish })
}

func (p *pending) send(i int) {
	p.sent[i] = true
	for len(p.byFinish) > 0 && p.sent[p.byFinish[0]] {
		p.byFinish = p.byFinish[1:]
	}
}

func pairOverlaps(a, b []*entry, index *sameIndex, identity func(map[string]any) string) ([]int, []*alikePairs) {
	partner, alike := make([]int, len(a)), make([]*alikePairs, len(a))
	classes := map[string]*alikePairs{}
	taken := make([]bool, len(b))
	for i := range partner {
		partner[i] = -1
	}
	inB := byStart(b)
	startRank := make([]int, len(b))
	for rank, j := range inB {
		startRank[j] = rank
	}
	identities := map[string]map[string][]int{}
	sameIdentity := func(x *entry) []int {
		sig := noiseSignature(x.noise)
		ids, ok := identities[sig]
		if !ok {
			ids = map[string][]int{}
			for _, j := range inB {
				id := identity(maskedValue(b[j], x))
				ids[id] = append(ids[id], j)
			}
			identities[sig] = ids
		}
		return ids[identity(maskedValue(x, x))]
	}
	inA := byStart(a)
	for _, pass := range []struct {
		candidates func(*entry) []int
		sender     bool
		alike      bool
	}{{index.of, true, true}, {sameIdentity, true, false}, {index.of, false, true}, {sameIdentity, false, false}} {
		for _, i := range inA {
			if partner[i] >= 0 {
				continue
			}
			best := -1
			candidates := pass.candidates(a[i])
			for _, j := range candidates {
				if !taken[j] && (!pass.sender || a[i].sender == b[j].sender) && (best < 0 || startRank[j] < startRank[best]) {
					best = j
				}
			}
			if best >= 0 {
				partner[i], taken[best] = best, true
			}
			if best >= 0 && pass.alike {
				class := fmt.Sprint(pass.sender, candidates[0], " ", noiseSignature(a[i].noise))
				if pass.sender {
					class += a[i].sender
				}
				if classes[class] == nil {
					classes[class] = &alikePairs{}
				}
				alike[i] = classes[class]
				alike[i].xs, alike[i].ys = append(alike[i].xs, i), append(alike[i].ys, best)
			}
		}
	}
	return partner, alike
}

func arrangeOverlaps(a, b []*entry, identity func(map[string]any) string) ([]*entry, []*entry) {
	timed := func(e *entry) bool { return e.span != nil }
	if len(a) == 0 || len(b) == 0 || !allOf(a, timed) || !allOf(b, timed) || !anyOverlap(a) && !anyOverlap(b) {
		return a, b
	}
	index := newSameIndex(b)
	if len(a) == len(b) {
		aligned := true
		for i, x := range a {
			if !slices.Contains(index.of(x), i) {
				aligned = false
				break
			}
		}
		if aligned {
			return a, b
		}
	}

	partner, alike := pairOverlaps(a, b, index, identity)

	rankOfB := make([]int, len(b))
	for j := range rankOfB {
		rankOfB[j] = -1
	}
	for i, j := range partner {
		if j >= 0 {
			rankOfB[j] = i
		}
	}
	nodes := make([]overlapNode, 0, len(a)+len(b))
	for i, j := range partner {
		nodes = append(nodes, overlapNode{x: i, y: j, rank: i, alike: alike[i]})
	}
	for j, rank := range rankOfB {
		if rank < 0 {
			if j > 0 {
				rankOfB[j] = rankOfB[j-1]
			}
			nodes = append(nodes, overlapNode{x: -1, y: j, rank: rankOfB[j]})
		}
	}
	slices.SortStableFunc(nodes, func(m, n overlapNode) int { return m.rank - n.rank })

	left, right := newPending(a), newPending(b)
	var outA, outB []*entry
	for len(nodes) > 0 {
		x, y := -1, -1
		at := -1
		for _, settled := range []bool{true, false} {
			if at < 0 {
				at = slices.IndexFunc(nodes, func(n overlapNode) (ok bool) {
					x, y, ok = n.pick(left, right, settled)
					return ok
				})
			}
		}
		if at >= 0 {
			nodes[at].take(x, y)
			nodes = slices.Delete(nodes, at, at+1)
		} else {
			at = slices.IndexFunc(nodes, func(n overlapNode) bool {
				if n.alike == nil {
					x, y = n.x, n.y
				} else {
					x, y = left.firstReady(n.alike.xs), n.alike.ys[0]
				}
				return x >= 0 && left.ready(x)
			})
			nodes[at].take(x, y)
			nodes[at] = overlapNode{x: -1, y: y, rank: nodes[at].rank}
			y = -1
		}
		if x >= 0 {
			left.send(x)
			outA = append(outA, a[x])
		}
		if y >= 0 {
			right.send(y)
			outB = append(outB, b[y])
		}
	}
	return outA, outB
}

func allOf(entries []*entry, ok func(*entry) bool) bool {
	return !slices.ContainsFunc(entries, func(e *entry) bool { return !ok(e) })
}

func timeValue(v any) (time.Time, bool) {
	switch v := v.(type) {
	case string:
		return parseTime(v)
	case json.Number:
		if f, err := v.Float64(); err == nil {
			return unixTime(f)
		}
	case float64:
		return unixTime(v)
	case int64:
		return unixTime(float64(v))
	case int:
		return unixTime(float64(v))
	}
	return time.Time{}, false
}

func unixTime(f float64) (time.Time, bool) {
	switch {
	case f >= 1e8 && f < 1e11:
		return time.UnixMilli(int64(f * 1000)), true
	case f >= 1e11 && f < 1e14:
		return time.UnixMilli(int64(f)), true
	}
	return time.Time{}, false
}

func (s *Side) openDuring(from, to time.Time) bool {
	if to.Before(from) {
		from, to = to, from
	}
	unit := time.Millisecond
	if from.Equal(from.Truncate(time.Second)) && to.Equal(to.Truncate(time.Second)) {
		unit = time.Second
	}
	return slices.ContainsFunc(s.Calls, func(c record.Call) bool {
		return c.Span != nil && !c.Span.From.IsZero() && !c.Span.From.Truncate(unit).After(from) && !c.Span.To.Before(to)
	})
}

func (r *Report) findOverlapTimes(a, b *Side) {
	rows := map[string]int{}
	for _, d := range r.Database {
		if d.A == nil || d.B == nil || d.A.Kind != d.B.Kind || len(d.Fields) == 0 {
			continue
		}
		timing := true
		for _, f := range d.Fields {
			x, okA := timeValue(f.A)
			y, okB := timeValue(f.B)
			if !okA || !okB || !a.openDuring(x, y) && !b.openDuring(x, y) {
				timing = false
				break
			}
		}
		if timing {
			rows[d.Table]++
		}
	}
	for _, table := range sortedKeys(rows) {
		count := "1 row"
		if n := rows[table]; n > 1 {
			count = fmt.Sprintf("%d rows", n)
		}
		r.Warnings = append(r.Warnings, fmt.Sprintf("possible timing difference: %s in %s changed only in times that can vary while requests overlap. Unchanged code can cause this, and so can a real bug. Rerun the check. If the difference comes and goes, have the scenario wait for one request before sending the next.", count, table))
	}
}
