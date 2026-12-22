package diff

import (
	"bytes"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const shortestSecretInBody = 8

var senderHeader = regexp.MustCompile(`(?i)^(authorization|.*(api-?key|token|session|user|tenant|account).*)$`)

type senderSide struct {
	calls  []record.Call
	parts  []map[string]string
	values map[string]map[string]bool
	issued map[string]string
}

func newSenderSide(calls []record.Call) *senderSide {
	s := &senderSide{calls: calls, parts: make([]map[string]string, len(calls)), values: map[string]map[string]bool{}, issued: map[string]string{}}
	for i, c := range calls {
		s.parts[i] = senderParts(c)
		for name, value := range s.parts[i] {
			if s.values[name] == nil {
				s.values[name] = map[string]bool{}
			}
			s.values[name][value] = true
		}
	}
	return s
}

func senderParts(c record.Call) map[string]string {
	out := map[string]string{}
	if c.Traffic == nil {
		return out
	}
	varies := map[string]bool{}
	for _, list := range c.Traffic.ResponseHeaders.Values("Vary") {
		for _, name := range strings.Split(list, ",") {
			varies[http.CanonicalHeaderKey(strings.TrimSpace(name))] = true
		}
	}
	for name, values := range c.Traffic.Headers {
		switch {
		case name == "Cookie":
			for _, cookie := range (&http.Request{Header: http.Header{"Cookie": values}}).Cookies() {
				out["Cookie "+cookie.Name] = cookie.Value
			}
		case varies[name] || senderHeader.MatchString(name):
			out[name] = strings.Join(values, "\n")
		}
	}
	return out
}

func requestKey(c record.Call) string {
	return c.Method + " " + c.Path + " " + canonical(c.Query) + " " + canonical(c.Request)
}

func (s *senderSide) issuer(value string) string {
	if from, ok := s.issued[value]; ok {
		return from
	}
	secret := []byte(value[strings.LastIndexByte(value, ' ')+1:])
	from := ""
	for i, c := range s.calls {
		if c.Traffic == nil || len(secret) == 0 {
			continue
		}
		inCookie := slices.ContainsFunc((&http.Response{Header: c.Traffic.ResponseHeaders}).Cookies(), func(k *http.Cookie) bool { return k.Value == string(secret) })
		if !inCookie && (len(secret) < shortestSecretInBody || !bytes.Contains(c.Traffic.ResponseBody, secret)) {
			continue
		}
		earlier, key := 0, requestKey(c)
		for _, other := range s.calls[:i] {
			if other.Span.Finish < c.Span.Start && requestKey(other) == key {
				earlier++
			}
		}
		from = fmt.Sprint(key, " ", earlier)
		break
	}
	s.issued[value] = from
	return from
}

func (s *senderSide) label(other *senderSide, name, value string) string {
	if other.values[name][value] {
		return "= " + value
	}
	if from := s.issuer(value); from != "" {
		return "from " + from
	}
	return ""
}

func sendersOf(a, b []record.Call) ([]string, []string) {
	out := [2][]string{make([]string, len(a)), make([]string, len(b))}
	if !allTimed(a) || !allTimed(b) || !callsOverlap(a) && !callsOverlap(b) {
		return out[0], out[1]
	}
	groups := map[string]*[2][]int{}
	for side, calls := range [2][]record.Call{a, b} {
		for i, c := range calls {
			key := requestKey(c)
			if groups[key] == nil {
				groups[key] = &[2][]int{}
			}
			groups[key][side] = append(groups[key][side], i)
		}
	}
	var sides [2]*senderSide
	for _, g := range groups {
		if len(g[0]) == 0 || len(g[1]) == 0 || len(g[0])+len(g[1]) < 3 {
			continue
		}
		if sides[0] == nil {
			sides = [2]*senderSide{newSenderSide(a), newSenderSide(b)}
		}
		values := [2]map[string]map[string]bool{{}, {}}
		for side, s := range sides {
			for _, i := range g[side] {
				for name, value := range s.parts[i] {
					if values[side][name] == nil {
						values[side][name] = map[string]bool{}
					}
					values[side][name][value] = true
				}
			}
		}
		for _, name := range sortedKeys(values[0]) {
			if len(values[0][name]) < 2 && len(values[1][name]) < 2 || values[1][name] == nil {
				continue
			}
			for side, s := range sides {
				for _, i := range g[side] {
					if value, ok := s.parts[i][name]; ok {
						out[side][i] += name + s.label(sides[1-side], name, value) + "\n"
					}
				}
			}
		}
	}
	return out[0], out[1]
}

func callsOverlap(calls []record.Call) bool {
	spans := spansOf(calls)
	slices.SortFunc(spans, func(x, y *record.Span) int { return x.Start - y.Start })
	return spansOverlap(spans)
}

func spansOf(calls []record.Call) []*record.Span {
	out := make([]*record.Span, len(calls))
	for i, c := range calls {
		out[i] = c.Span
	}
	return out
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
