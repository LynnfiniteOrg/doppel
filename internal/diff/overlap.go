package diff

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const overlapNoise = "responses: overlapping requests (order)"

func spansOf(calls []record.Call) []*record.Span {
	out := make([]*record.Span, len(calls))
	for i, c := range calls {
		out[i] = c.Span
	}
	return out
}

func metaSpans(metas []responseMeta, calls []record.Call) []*record.Span {
	out := make([]*record.Span, len(metas))
	for i, m := range metas {
		out[i] = calls[m.call].Span
	}
	return out
}

func allTimed(calls []record.Call) bool {
	return !slices.ContainsFunc(calls, func(c record.Call) bool { return c.Span == nil })
}

func setSpans(entries []*entry, spans []*record.Span) {
	if len(entries) != len(spans) {
		return
	}
	for i, e := range entries {
		e.span = spans[i]
	}
}

func anyOverlap(entries []*entry) bool {
	finish := -1
	for _, e := range slices.SortedFunc(slices.Values(entries), func(x, y *entry) int { return x.span.Start - y.span.Start }) {
		if e.span.Start < finish {
			return true
		}
		finish = max(finish, e.span.Finish)
	}
	return false
}

type overlapNode struct {
	x, y int
	rank int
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

func (p *pending) send(i int) {
	p.sent[i] = true
	for len(p.byFinish) > 0 && p.sent[p.byFinish[0]] {
		p.byFinish = p.byFinish[1:]
	}
}

func (r *Report) arrangeOverlaps(a, b []*entry, identity func(map[string]any) string) ([]*entry, []*entry) {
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

	partner := make([]int, len(a))
	taken := make([]bool, len(b))
	for i, x := range a {
		partner[i] = -1
		for _, j := range index.of(x) {
			if !taken[j] {
				partner[i], taken[j] = j, true
				break
			}
		}
	}
	byIdentity := map[string][]int{}
	for j, y := range b {
		if !taken[j] {
			id := identity(y.value)
			byIdentity[id] = append(byIdentity[id], j)
		}
	}
	for i, x := range a {
		if partner[i] >= 0 {
			continue
		}
		id := identity(x.value)
		if js := byIdentity[id]; len(js) > 0 {
			partner[i], taken[js[0]] = js[0], true
			byIdentity[id] = js[1:]
		}
	}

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
		nodes = append(nodes, overlapNode{x: i, y: j, rank: i})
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
		at := slices.IndexFunc(nodes, func(n overlapNode) bool { return left.ready(n.x) && right.ready(n.y) })
		if at < 0 {
			at = slices.IndexFunc(nodes, func(n overlapNode) bool { return n.x >= 0 && left.ready(n.x) })
			nodes = slices.Insert(nodes, at+1, overlapNode{x: -1, y: nodes[at].y, rank: nodes[at].rank})
			nodes[at].y = -1
		}
		n := nodes[at]
		nodes = slices.Delete(nodes, at, at+1)
		if n.x >= 0 {
			left.send(n.x)
			outA = append(outA, a[n.x])
		}
		if n.y >= 0 {
			right.send(n.y)
			outB = append(outB, b[n.y])
		}
	}
	if !slices.Equal(a, outA) || !slices.Equal(b, outB) {
		r.addNoise(overlapNoise)
	}
	return outA, outB
}

func allOf(entries []*entry, ok func(*entry) bool) bool {
	return !slices.ContainsFunc(entries, func(e *entry) bool { return !ok(e) })
}

func timeValue(v any) (time.Time, bool) {
	switch v := v.(type) {
	case string:
		for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02 15:04:05.999999999Z07", "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
			if t, err := time.Parse(layout, v); err == nil {
				return t, true
			}
		}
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
	from, to = from.Truncate(time.Second), to.Truncate(time.Second)
	return slices.ContainsFunc(s.Calls, func(c record.Call) bool {
		return c.Span != nil && !c.Span.From.IsZero() && !c.Span.From.Truncate(time.Second).After(from) && !c.Span.To.Before(to)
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
			if !okA || !okB || !a.openDuring(x, y) || !b.openDuring(x, y) {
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
