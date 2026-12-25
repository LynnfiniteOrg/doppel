package diff

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type callGroup struct{ a, b []int }

func groupCalls(a, b []record.Call, mixed map[string]bool, doneA, doneB []bool, key func(record.Call) string) []*callGroup {
	var groups []*callGroup
	byKey := map[string]*callGroup{}
	group := func(c record.Call) *callGroup {
		k := key(c)
		if byKey[k] == nil {
			byKey[k] = &callGroup{}
			groups = append(groups, byKey[k])
		}
		return byKey[k]
	}
	for i, c := range a {
		if mixed[c.Service] && !doneA[i] {
			g := group(c)
			g.a = append(g.a, i)
		}
	}
	for j, c := range b {
		if mixed[c.Service] && !doneB[j] {
			g := group(c)
			g.b = append(g.b, j)
		}
	}
	return groups
}

func callKind(c record.Call) string {
	return canonical([]any{c.Service, c.Kind, c.Method, c.Host})
}

func callPath(c record.Call) string { return callKind(c) + c.Path }

func callContent(c record.Call) string {
	c = newestShape(c)
	return callPath(c) + canonical([]any{c.Status, c.Query, c.Request, c.Response})
}

var counter = regexp.MustCompile(`\d{4,}`)

func steady(s string) string {
	if strings.Trim(s, "0123456789") != "" {
		return counter.ReplaceAllString(s, "#")
	}
	if len(s) > 8 {
		return "#"
	}
	return s
}

func leaves(at string, v any, visit func(at, value string)) {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			if k != "invoice_prefix" {
				leaves(at+"."+k, x, visit)
			}
		}
	case []any:
		for _, x := range v {
			leaves(at+"[]", x, visit)
		}
	default:
		visit(at, steady(fmt.Sprint(v)))
	}
}

func likePath(c record.Call) string { return callKind(c) + steady(c.Path) }

type alike struct{ a, b map[string]bool }

func newAlike(a, b []record.Call, mixed map[string]bool) alike {
	seen := func(calls []record.Call) map[string]bool {
		out := map[string]bool{}
		for _, c := range calls {
			if mixed[c.Service] {
				path := likePath(c)
				leaves("", askedAndAnswered(c), func(at, value string) { out[path+at+"="+value] = true })
			}
		}
		return out
	}
	return alike{seen(a), seen(b)}
}

func askedAndAnswered(c record.Call) any {
	c = newestShape(c)
	return []any{c.Status, map[string]any{"query": c.Query, "request": c.Request}, map[string]any{"response": c.Response}}
}

func (l alike) key(c record.Call, v any) string {
	path := likePath(c)
	var shared []string
	leaves("", v, func(at, value string) {
		if leaf := path + at + "=" + value; l.a[leaf] && l.b[leaf] {
			shared = append(shared, at+"="+value)
		}
	})
	slices.Sort(shared)
	return path + strings.Join(shared, "\n")
}

func (l alike) whole(c record.Call) string { return l.key(c, askedAndAnswered(c)) }

func (l alike) asked(c record.Call) string {
	if c.Kind == record.Webhook {
		event, _ := c.Request.(map[string]any)
		return likePath(c) + fmt.Sprint(event["type"])
	}
	return l.key(c, []any{map[string]any{"query": c.Query, "request": c.Request}})
}

type callPairs struct {
	pairs            [][2]int
	newestA, newestB []bool
}

func pairCalls(a, b []record.Call, mixed map[string]bool) callPairs {
	p := callPairs{newestA: make([]bool, len(a)), newestB: make([]bool, len(b))}
	doneA, doneB := make([]bool, len(a)), make([]bool, len(b))
	pair := func(i, j int) {
		doneA[i], doneB[j] = true, true
		p.pairs = append(p.pairs, [2]int{i, j})
		if a[i].APIVersion != b[j].APIVersion {
			p.newestA[i], p.newestB[j] = true, true
		}
	}
	like := newAlike(a, b, mixed)
	for _, key := range []func(record.Call) string{callContent, like.whole, like.asked} {
		for _, g := range groupCalls(a, b, mixed, doneA, doneB, key) {
			for n := range min(len(g.a), len(g.b)) {
				pair(g.a[n], g.b[n])
			}
		}
	}
	for _, key := range []func(record.Call) string{callPath, callKind} {
		sameVersion := func(c record.Call) string { return key(c) + " " + c.APIVersion }
		for _, g := range groupCalls(a, b, mixed, doneA, doneB, sameVersion) {
			for n := range min(len(g.a), len(g.b)) {
				pair(g.a[n], g.b[n])
			}
		}
		for _, g := range groupCalls(a, b, mixed, doneA, doneB, key) {
			if len(g.a) == 0 || len(g.b) == 0 {
				continue
			}
			for n := range min(len(g.a), len(g.b)) {
				pair(g.a[n], g.b[n])
			}
			for _, i := range g.a {
				p.newestA[i] = true
			}
			for _, j := range g.b {
				p.newestB[j] = true
			}
		}
	}
	return p
}

func share(pairs [][2]int, x, y []bool) {
	for _, p := range pairs {
		either := x[p[0]] || y[p[1]]
		x[p[0]], y[p[1]] = either, either
	}
}

func inComparableShape(calls []record.Call, newest []bool) []record.Call {
	if !slices.Contains(newest, true) {
		return calls
	}
	out := slices.Clone(calls)
	for i := range out {
		if newest[i] {
			out[i] = newestShape(out[i])
		}
	}
	return out
}

func comparableCalls(a, b, control *Side) (ac, bc, cc []record.Call, keysA, keysB sideKeys) {
	if control != nil {
		cc = control.Calls
	}
	sides, keysA, keysB := takeKeysOff(a.Calls, b.Calls, cc)
	ac, bc, cc = sides[0], sides[1], sides[2]
	mixed := mixedVersions(a, b, control)
	if len(mixed) == 0 {
		return ac, bc, cc, keysA, keysB
	}
	ab := pairCalls(ac, bc, mixed)
	if control != nil {
		again := pairCalls(ac, cc, mixed)
		for i, newest := range again.newestA {
			ab.newestA[i] = ab.newestA[i] || newest
		}
		share(ab.pairs, ab.newestA, ab.newestB)
		share(again.pairs, ab.newestA, again.newestB)
		cc = inComparableShape(cc, again.newestB)
	}
	return inComparableShape(ac, ab.newestA), inComparableShape(bc, ab.newestB), cc, keysA, keysB
}

func tradedVersions(a, b *Side, service, kind string) []string {
	only := func(calls []record.Call) []record.Call {
		return slices.DeleteFunc(slices.Clone(calls), func(c record.Call) bool {
			return c.Service != service || c.Kind != kind || c.APIVersion == ""
		})
	}
	ac, bc := only(a.Calls), only(b.Calls)
	var traded []string
	all := map[string]bool{service: true}
	for _, g := range groupCalls(ac, bc, all, make([]bool, len(ac)), make([]bool, len(bc)), newAlike(ac, bc, all).whole) {
		if len(g.a) != len(g.b) {
			continue
		}
		var before, after []string
		for n := range g.a {
			before, after = append(before, ac[g.a[n]].APIVersion), append(after, bc[g.b[n]].APIVersion)
		}
		slices.Sort(before)
		slices.Sort(after)
		for n := range before {
			if before[n] != after[n] {
				traded = append(traded, fmt.Sprintf("%s to %s", before[n], after[n]))
			}
		}
	}
	slices.Sort(traded)
	return slices.Compact(traded)
}

func (r *Report) noteVersionChanges(title, service string, a, b *Side) {
	sameKeys := func(x, y map[string]string) bool { return versionList(x) == versionList(y) }
	before, after := versionsOf(a, service, record.Request), versionsOf(b, service, record.Request)
	hooksBefore, hooksAfter := versionsOf(a, service, record.Webhook), versionsOf(b, service, record.Webhook)
	callsChanged := len(before) > 0 && len(after) > 0 && !sameKeys(before, after)
	hooksChanged := len(hooksBefore) > 0 && len(hooksAfter) > 0 && !sameKeys(hooksBefore, hooksAfter)
	if callsChanged {
		r.Notes = append(r.Notes, fmt.Sprintf("%s API version: %s before, %s after. Answers are compared by what they say, not by how each version arranges them.",
			title, versionList(before), versionList(after)))
	}
	if hooksChanged && !(callsChanged && sameKeys(before, hooksBefore) && sameKeys(after, hooksAfter)) {
		r.Notes = append(r.Notes, fmt.Sprintf("%s webhook version: %s before, %s after. Events are compared by what they say, not by how each version arranges them.",
			title, versionList(hooksBefore), versionList(hooksAfter)))
	}
	for _, k := range []struct {
		what, kind string
		noted      bool
	}{{"calls", record.Request, callsChanged}, {"webhooks", record.Webhook, hooksChanged}} {
		if k.noted {
			continue
		}
		if traded := tradedVersions(a, b, service, k.kind); len(traded) > 0 {
			r.Notes = append(r.Notes, fmt.Sprintf("Some %s %s changed version: %s. These are compared by what they say, not by how each version arranges them.",
				title, k.what, strings.Join(traded, ", ")))
		}
	}
}
