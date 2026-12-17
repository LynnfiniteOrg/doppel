package mailgun

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailmsg"
)

func (f *Fake) addEvents(domain, id string, email map[string]any, testMode bool) {
	scheduled := false
	if s, ok := email["scheduled_at"].(string); ok {
		if t, err := time.Parse(time.RFC3339, s); err == nil && t.After(f.clock()) {
			scheduled = true
		}
	}
	var recipients []string
	for _, field := range []string{"to", "cc", "bcc"} {
		if list, ok := email[field].([]any); ok {
			for _, v := range list {
				if s, ok := v.(string); ok {
					if b := mailmsg.Bare(s); b != "" {
						recipients = append(recipients, b)
					}
				}
			}
		}
	}
	str := func(k string) string { s, _ := email[k].(string); return s }
	join := func(k string) string {
		var parts []string
		if list, ok := email[k].([]any); ok {
			for _, v := range list {
				parts = append(parts, fmt.Sprint(v))
			}
		}
		return strings.Join(parts, ", ")
	}
	headers := map[string]any{"to": join("to"), "message-id": strings.Trim(id, "<>"), "from": str("from"), "subject": str("subject")}
	var attachments []any
	if list, ok := email["attachments"].([]any); ok {
		for _, a := range list {
			if m, ok := a.(map[string]any); ok {
				attachments = append(attachments, map[string]any{"filename": m["filename"], "content-type": m["content_type"], "size": m["size"]})
			}
		}
	}
	tags := []any{}
	if list, ok := email["tags"].([]any); ok {
		tags = list
	}
	vars := map[string]any{}
	if m, ok := email["metadata"].(map[string]any); ok {
		vars = m
	}
	ts := float64(f.clock().UnixNano()) / 1e9
	sender := mailmsg.Bare(str("from"))
	for _, rcpt := range recipients {
		_, rdomain, _ := strings.Cut(rcpt, "@")
		suppressed := f.suppressedBy(domain, rcpt, tags)
		for _, kind := range []string{"accepted", "delivered"} {
			if kind == "delivered" && scheduled {
				continue
			}
			if kind == "delivered" && suppressed != "" {
				kind = "failed"
			}
			f.data.EventCounter++
			item := map[string]any{
				"id":               fmt.Sprintf("doppelevent%011d", f.data.EventCounter),
				"event":            kind,
				"timestamp":        ts,
				"log-level":        "info",
				"recipient":        rcpt,
				"recipient-domain": rdomain,
				"tags":             tags,
				"user-variables":   vars,
				"flags":            map[string]any{"is-authenticated": true, "is-test-mode": testMode, "is-routed": false, "is-big": false},
				"envelope":         map[string]any{"sender": sender, "targets": rcpt, "transport": "smtp"},
				"message":          map[string]any{"headers": headers, "attachments": nonNil(attachments)},
			}
			switch kind {
			case "accepted":
				item["method"] = "HTTP"
			case "delivered":
				item["delivery-status"] = map[string]any{
					"code": 250, "message": "OK", "description": "", "enhanced-code": "", "attempt-no": 1, "tls": true,
					"certificate-verified": true, "mx-host": "doppel-fake-mailgun", "session-seconds": 0, "utf8": true,
				}
			case "failed":
				s := suppressionFailures[suppressed]
				item["log-level"] = "error"
				item["severity"] = "permanent"
				item["reason"] = s.reason
				item["delivery-status"] = map[string]any{
					"code": s.code, "message": "", "description": s.description, "enhanced-code": "", "attempt-no": 1,
					"session-seconds": 0,
				}
			}
			f.data.Events = append(f.data.Events, &event{Domain: domain, Seq: f.data.EventCounter, Item: item})
		}
	}
}

func nonNil(l []any) []any {
	if l == nil {
		return []any{}
	}
	return l
}

var eventParams = map[string]bool{
	"begin": true, "end": true, "ascending": true, "limit": true, "event": true, "recipient": true,
	"from": true, "to": true, "subject": true, "message-id": true, "tags": true, "severity": true,
}

type page struct {
	Query string `json:"q"`
	Mode  string `json:"m,omitempty"`
	Seq   int    `json:"s,omitempty"`
}

type search struct {
	asc        bool
	begin, end *float64
	limit      int
	filters    map[string][][][]term
}

type term struct {
	not   bool
	value string
}

func (f *Fake) events(r *http.Request, domain, token string) (map[string]any, *apiError) {
	q := r.URL.Query()
	p := page{}
	if token != "" {
		b, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil || json.Unmarshal(b, &p) != nil {
			return nil, badRequest("Invalid page token: " + token)
		}
		if q, err = url.ParseQuery(p.Query); err != nil {
			return nil, badRequest("Invalid page token: " + token)
		}
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !eventParams[k] {
			return nil, badRequest(fmt.Sprintf("doppel's fake Mailgun does not support the events parameter %q", k))
		}
	}
	s, e := parseSearch(q)
	if e != nil {
		return nil, e
	}
	f.mu.Lock()
	var matched []*event
	for _, ev := range f.data.Events {
		if ev.Domain == domain && s.match(ev.Item) {
			matched = append(matched, ev)
		}
	}
	f.mu.Unlock()
	sort.SliceStable(matched, func(i, j int) bool {
		if s.asc {
			return matched[i].Seq < matched[j].Seq
		}
		return matched[i].Seq > matched[j].Seq
	})
	later := func(a, b int) bool {
		if s.asc {
			return a > b
		}
		return a < b
	}
	var window []*event
	switch p.Mode {
	case "":
		window = matched
	case "after":
		for _, ev := range matched {
			if later(ev.Seq, p.Seq) {
				window = append(window, ev)
			}
		}
	case "from":
		for _, ev := range matched {
			if !later(p.Seq, ev.Seq) {
				window = append(window, ev)
			}
		}
	case "before", "through":
		for _, ev := range matched {
			if later(p.Seq, ev.Seq) || (p.Mode == "through" && ev.Seq == p.Seq) {
				window = append(window, ev)
			}
		}
		if len(window) > s.limit {
			window = window[len(window)-s.limit:]
		}
	case "last":
		window = matched
		if len(window) > s.limit {
			window = window[len(window)-s.limit:]
		}
	default:
		return nil, badRequest("Invalid page token: " + token)
	}
	if len(window) > s.limit {
		window = window[:s.limit]
	}
	items := []any{}
	for _, ev := range window {
		items = append(items, ev.Item)
	}
	query := q.Encode()
	base := f.url(r) + "/v3/" + domain + "/events/"
	link := func(mode string, seq int) string {
		b, _ := json.Marshal(page{Query: query, Mode: mode, Seq: seq})
		return base + base64.RawURLEncoding.EncodeToString(b)
	}
	next, prev := link("", 0), link("", 0)
	switch p.Mode {
	case "after":
		next, prev = link("after", p.Seq), link("through", p.Seq)
	case "from":
		next, prev = link("from", p.Seq), link("before", p.Seq)
	case "before":
		next, prev = link("from", p.Seq), link("before", p.Seq)
	case "through":
		next, prev = link("after", p.Seq), link("through", p.Seq)
	case "last":
		next, prev = link("last", 0), link("last", 0)
	}
	if len(window) > 0 {
		next = link("after", window[len(window)-1].Seq)
		prev = link("before", window[0].Seq)
	}
	return map[string]any{
		"items": items,
		"paging": map[string]any{
			"first": link("", 0), "last": link("last", 0), "next": next, "previous": prev,
		},
	}, nil
}

func parseSearch(q url.Values) (*search, *apiError) {
	s := &search{limit: 100, filters: map[string][][][]term{}}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return nil, badRequest("Invalid limit: " + v)
		}
		if n > 300 {
			return nil, badRequest("Limit can not be greater than 300")
		}
		s.limit = n
	}
	for _, k := range []string{"begin", "end"} {
		if v := q.Get(k); v != "" {
			t, err := eventTime(v)
			if err != nil {
				return nil, badRequest(fmt.Sprintf("Invalid %s: %s", k, v))
			}
			if k == "begin" {
				s.begin = &t
			} else {
				s.end = &t
			}
		}
	}
	switch v := q.Get("ascending"); v {
	case "yes":
		s.asc = true
	case "no", "":
	default:
		return nil, badRequest("Invalid ascending: " + v + " (yes or no)")
	}
	if s.begin != nil && s.end != nil {
		s.asc = *s.begin <= *s.end
		if !s.asc {
			s.begin, s.end = s.end, s.begin
		}
	} else if s.begin != nil && q.Get("ascending") == "" {
		s.asc = true
	}
	for k := range q {
		if k == "begin" || k == "end" || k == "ascending" || k == "limit" {
			continue
		}
		for _, v := range q[k] {
			expr, err := parseExpr(v)
			if err != nil {
				return nil, badRequest(fmt.Sprintf("Invalid filter expression for %s: %v", k, err))
			}
			s.filters[k] = append(s.filters[k], expr)
		}
	}
	return s, nil
}

func eventTime(v string) (float64, error) {
	if n, err := strconv.ParseFloat(v, 64); err == nil {
		return n, nil
	}
	t, err := deliveryTime(v)
	if err != nil {
		return 0, err
	}
	return float64(t.UnixNano()) / 1e9, nil
}

func parseExpr(v string) ([][]term, error) {
	if strings.ContainsAny(v, "()") {
		return nil, fmt.Errorf("doppel's fake Mailgun does not support parentheses")
	}
	var tokens []string
	for rest := strings.TrimSpace(v); rest != ""; rest = strings.TrimSpace(rest) {
		if rest[0] == '"' {
			end := strings.IndexByte(rest[1:], '"')
			if end < 0 {
				return nil, fmt.Errorf("unterminated quote")
			}
			tokens = append(tokens, "\x00"+rest[1:end+1])
			rest = rest[end+2:]
			continue
		}
		i := strings.IndexAny(rest, " \t")
		if i < 0 {
			i = len(rest)
		}
		tokens = append(tokens, rest[:i])
		rest = rest[i:]
	}
	var out [][]term
	var and []term
	not := false
	expectValue := true
	for _, tok := range tokens {
		switch {
		case tok == "OR" && !expectValue:
			out = append(out, and)
			and, expectValue = nil, true
		case tok == "AND" && !expectValue:
			expectValue = true
		case tok == "NOT" && expectValue:
			not = !not
		case expectValue:
			and = append(and, term{not: not, value: strings.TrimPrefix(tok, "\x00")})
			not, expectValue = false, false
		default:
			return nil, fmt.Errorf("unexpected %q", strings.TrimPrefix(tok, "\x00"))
		}
	}
	if expectValue {
		return nil, fmt.Errorf("incomplete expression")
	}
	return append(out, and), nil
}

func (s *search) match(item map[string]any) bool {
	ts, _ := toFloat(item["timestamp"])
	if s.begin != nil && ts < *s.begin {
		return false
	}
	if s.end != nil && ts > *s.end {
		return false
	}
	for field, expressions := range s.filters {
		values := fieldValues(item, field)
		for _, expr := range expressions {
			ok := false
			for _, and := range expr {
				all := true
				for _, t := range and {
					if contains(values, t.value, field == "subject") == t.not {
						all = false
						break
					}
				}
				if all {
					ok = true
					break
				}
			}
			if !ok {
				return false
			}
		}
	}
	return true
}

func toFloat(v any) (float64, bool) {
	switch v := v.(type) {
	case float64:
		return v, true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	}
	return 0, false
}

func fieldValues(item map[string]any, field string) []string {
	msg, _ := item["message"].(map[string]any)
	headers, _ := msg["headers"].(map[string]any)
	str := func(v any) string { s, _ := v.(string); return s }
	addresses := func(v string) []string {
		out := []string{v}
		for _, a := range mailmsg.Addresses(v) {
			out = append(out, a.(string), mailmsg.Bare(a.(string)))
		}
		return out
	}
	switch field {
	case "event", "recipient", "severity":
		return []string{str(item[field])}
	case "from", "to":
		return addresses(str(headers[field]))
	case "subject", "message-id":
		return []string{str(headers[field])}
	case "tags":
		var out []string
		if list, ok := item["tags"].([]any); ok {
			for _, t := range list {
				out = append(out, str(t))
			}
		}
		return out
	}
	return nil
}

func contains(values []string, want string, substring bool) bool {
	for _, v := range values {
		if v == "" {
			continue
		}
		if strings.EqualFold(v, want) || (substring && strings.Contains(strings.ToLower(v), strings.ToLower(want))) {
			return true
		}
	}
	return false
}
