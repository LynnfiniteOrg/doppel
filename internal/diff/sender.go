package diff

import (
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const notSent = "\x00"

var senderHeader = regexp.MustCompile(`(?i)^(authorization|.*(key|token|session|user|tenant|account).*)$`)

func senderParts(c record.Call) map[string]string {
	varies := map[string]bool{}
	for _, list := range c.Traffic.ResponseHeaders.Values("Vary") {
		for _, name := range strings.Split(list, ",") {
			varies[http.CanonicalHeaderKey(strings.TrimSpace(name))] = true
		}
	}
	out := map[string]string{}
	for name, values := range c.Traffic.Headers {
		switch {
		case name == "Cookie":
			for _, cookie := range (&http.Request{Header: http.Header{"Cookie": values}}).Cookies() {
				out["Cookie "+cookie.Name] = cookie.Value
			}
		case (varies[name] || senderHeader.MatchString(name)) && !strings.HasPrefix(name, "Idempotency"):
			out[name] = strings.Join(values, "\n")
		}
	}
	return out
}

func requestKey(c record.Call) string {
	return c.Method + " " + c.Path + " " + canonical(c.Query) + " " + canonical(c.Request)
}

func responseKey(c record.Call) string { return fmt.Sprint(c.Status, " ", canonical(c.Response)) }

type sameRequests struct {
	calls [2][]record.Call
	at    [2][]int
}

func sendersOf(a, b []record.Call, keepOrder bool) ([]string, []string) {
	sides := [2][]record.Call{a, b}
	out := [2][]string{make([]string, len(a)), make([]string, len(b))}
	if !allTimed(a) || !allTimed(b) || !callsOverlap(a) && !callsOverlap(b) {
		return out[0], out[1]
	}
	groups := map[string]*sameRequests{}
	for side, calls := range sides {
		for i, c := range calls {
			if c.Traffic == nil {
				continue
			}
			key := requestKey(c)
			if groups[key] == nil {
				groups[key] = &sameRequests{}
			}
			g := groups[key]
			g.calls[side], g.at[side] = append(g.calls[side], c), append(g.at[side], i)
		}
	}
	raced := sync.OnceValue(func() [2]racedLogins { return [2]racedLogins{racedLoginsOf(a), racedLoginsOf(b)} })
	for _, g := range groups {
		if !g.orderMatters() {
			continue
		}
		certain, unsure := g.label(raced())
		for side := range sides {
			seen := map[string]int{}
			for k, i := range g.at[side] {
				out[side][i] = certain[side][k]
				if keepOrder && unsure {
					seen[certain[side][k]]++
					out[side][i] += fmt.Sprint("#", seen[certain[side][k]])
				}
			}
		}
	}
	return out[0], out[1]
}

func (g *sameRequests) orderMatters() bool {
	if !callsOverlap(g.calls[0]) && !callsOverlap(g.calls[1]) || len(g.calls[0]) == 0 || len(g.calls[1]) == 0 {
		return false
	}
	first := responseKey(g.calls[0][0])
	differs := func(c record.Call) bool { return responseKey(c) != first }
	return slices.ContainsFunc(g.calls[0], differs) || slices.ContainsFunc(g.calls[1], differs)
}

func (g *sameRequests) label(raced [2]racedLogins) (certain [2][]string, unsure bool) {
	var parts [2][]map[string]string
	names := map[string]bool{}
	headers := map[string]bool{}
	for side, calls := range g.calls {
		certain[side] = make([]string, len(calls))
		for _, c := range calls {
			parts[side] = append(parts[side], senderParts(c))
			maps.Copy(names, keySet(parts[side][len(parts[side])-1]))
		}
	}
	for _, name := range sortedKeys(names) {
		values := [2]map[string]bool{{}, {}}
		for side := range parts {
			for _, p := range parts[side] {
				values[side][valueOf(p, name)] = true
			}
		}
		if len(values[0]) < 2 && len(values[1]) < 2 {
			continue
		}
		if !maps.Equal(values[0], values[1]) || raced[0].issuedAny(values[0]) || raced[1].issuedAny(values[1]) {
			unsure = true
			continue
		}
		for side := range parts {
			for k, p := range parts[side] {
				certain[side][k] += name + "=" + valueOf(p, name) + "\n"
			}
		}
	}
	for side, calls := range g.calls {
		for k, c := range calls {
			rest := maps.Clone(c.Traffic.Headers)
			delete(rest, "Cookie")
			for name := range parts[side][k] {
				delete(rest, name)
			}
			headers[canonical(headerValues(rest))] = true
		}
	}
	return certain, unsure || len(headers) > 1
}

func headerValues(h http.Header) map[string]any {
	out := make(map[string]any, len(h))
	for name, values := range h {
		out[name] = strings.Join(values, "\n")
	}
	return out
}

func keySet(m map[string]string) map[string]bool {
	out := make(map[string]bool, len(m))
	for k := range m {
		out[k] = true
	}
	return out
}

func valueOf(parts map[string]string, name string) string {
	if v, ok := parts[name]; ok {
		return v
	}
	return notSent
}

type racedLogins struct {
	calls    []record.Call
	firstUse map[string]int
}

func racedLoginsOf(calls []record.Call) racedLogins {
	out := racedLogins{firstUse: map[string]int{}}
	byEndpoint := map[string][]record.Call{}
	for _, c := range calls {
		if c.Traffic == nil {
			continue
		}
		byEndpoint[c.Method+" "+c.Path] = append(byEndpoint[c.Method+" "+c.Path], c)
		for _, value := range senderParts(c) {
			if first, used := out.firstUse[value]; !used || c.Span.Start < first {
				out.firstUse[value] = c.Span.Start
			}
		}
	}
	for _, endpoint := range sortedKeys(byEndpoint) {
		if same := byEndpoint[endpoint]; len(same) > 1 && callsOverlap(same) {
			out.calls = append(out.calls, same...)
		}
	}
	return out
}

func (l racedLogins) issuedAny(values map[string]bool) bool {
	return slices.ContainsFunc(l.calls, func(c record.Call) bool {
		body, cookies := "", []*http.Cookie(nil)
		for value := range values {
			secret := value[strings.LastIndexByte(value, ' ')+1:]
			if value == notSent || secret == "" || c.Span.Finish > l.firstUse[value] {
				continue
			}
			if body == "" {
				body, cookies = canonical(c.Response), (&http.Response{Header: c.Traffic.ResponseHeaders}).Cookies()
			}
			if len(secret) > 3 && strings.Contains(body, secret) || slices.ContainsFunc(cookies, func(k *http.Cookie) bool { return k.Value == secret }) {
				return true
			}
		}
		return false
	})
}

func callsOverlap(calls []record.Call) bool {
	spans := make([]*record.Span, len(calls))
	for i, c := range calls {
		spans[i] = c.Span
	}
	slices.SortFunc(spans, func(x, y *record.Span) int { return x.Start - y.Start })
	return spansOverlap(spans)
}

func spansOverlap(byStart []*record.Span) bool {
	finish := -1
	for _, s := range byStart {
		if s.Start < finish {
			return true
		}
		finish = max(finish, s.Finish)
	}
	return false
}
