package inbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	netmail "net/mail"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const (
	KindEmail   = "email"
	KindSMS     = "sms"
	KindWebhook = "webhook"
	KindSlack   = "slack"
)

type Entry struct {
	Index   int            `json:"index"`
	Kind    string         `json:"kind"`
	Service string         `json:"service"`
	Item    map[string]any `json:"item"`
}

type Filter struct {
	Kind    string
	Service string
	To      string
	Channel string
	Subject string
	Event   string
	URL     string
	Text    string
	After   int
}

type ExtractFunc func(record.Call) (section string, items []map[string]any, ok bool)

type Inbox struct {
	mu      sync.Mutex
	entries []Entry
	notify  chan struct{}
	extract ExtractFunc
	emails  map[string][]int
	indexed int
}

var observedServices = map[string]bool{
	"mail":     true,
	"mailgun":  true,
	"sendgrid": true,
	"postmark": true,
	"ses":      true,
	"sms":      true,
	"webhooks": true,
	"slack":    true,
}

func New(extract ExtractFunc) *Inbox {
	return &Inbox{
		notify:  make(chan struct{}),
		extract: extract,
	}
}

func ValidKind(kind string) bool {
	switch kind {
	case KindEmail, KindSMS, KindWebhook, KindSlack:
		return true
	}
	return false
}

func ParseFilter(q url.Values, extraAllowed ...string) (Filter, error) {
	allowed := map[string]bool{
		"kind": true, "service": true, "to": true, "channel": true,
		"subject": true, "event": true, "url": true, "text": true, "after": true,
	}
	for _, k := range extraAllowed {
		allowed[k] = true
	}
	for k := range q {
		if !allowed[k] {
			return Filter{}, fmt.Errorf("unknown query parameter %q", k)
		}
	}
	f := Filter{
		Kind:    q.Get("kind"),
		Service: q.Get("service"),
		To:      q.Get("to"),
		Channel: q.Get("channel"),
		Subject: q.Get("subject"),
		Event:   q.Get("event"),
		URL:     q.Get("url"),
		Text:    q.Get("text"),
	}
	if f.Kind != "" && !ValidKind(f.Kind) {
		return Filter{}, fmt.Errorf("kind must be email, sms, webhook or slack")
	}
	if v := q.Get("after"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return Filter{}, fmt.Errorf("after must be a non-negative integer")
		}
		f.After = n
	}
	return f, nil
}

func (in *Inbox) Attach(rec *record.Recorder) {
	if rec == nil {
		return
	}
	rec.Observe(func(service string, line []byte) {
		if !observedServices[service] {
			return
		}
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.UseNumber()
		var call record.Call
		if err := dec.Decode(&call); err != nil {
			return
		}
		in.RecordCall(call)
	})
}

func (in *Inbox) RecordCall(c record.Call) {
	if in.extract == nil {
		return
	}
	section, items, ok := in.extract(c)
	if !ok || len(items) == 0 {
		return
	}
	kind := kindFor(c.Service, section)
	if kind == "" {
		return
	}
	if kind == KindWebhook && (c.Status < 200 || c.Status >= 300) {
		return
	}
	in.mu.Lock()
	for _, item := range items {
		in.entries = append(in.entries, Entry{
			Index:   len(in.entries) + 1,
			Kind:    kind,
			Service: c.Service,
			Item:    maps.Clone(item),
		})
	}
	close(in.notify)
	in.notify = make(chan struct{})
	in.mu.Unlock()
}

func kindFor(service, section string) string {
	switch section {
	case "emails":
		return KindEmail
	case "sms":
		return KindSMS
	case "webhooks":
		return KindWebhook
	case "messages":
		if service == "slack" {
			return KindSlack
		}
	}
	return ""
}

func (in *Inbox) List(f Filter) ([]Entry, int) {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.filterLocked(f), len(in.entries)
}

func (in *Inbox) Wait(ctx context.Context, f Filter, count int) ([]Entry, int, bool) {
	if count <= 0 {
		count = 1
	}
	for {
		in.mu.Lock()
		ch := in.notify
		total := len(in.entries)
		items := in.filterLocked(f)
		in.mu.Unlock()
		if len(items) >= count {
			return items, total, true
		}
		select {
		case <-ch:
		case <-ctx.Done():
			in.mu.Lock()
			total = len(in.entries)
			items = in.filterLocked(f)
			in.mu.Unlock()
			return items, total, len(items) >= count
		}
	}
}

func (in *Inbox) filterLocked(f Filter) []Entry {
	out := []Entry{}
	if f.Kind == KindEmail && f.To != "" {
		indexes := in.emailIndexes(bareAddress(f.To))
		f.To = ""
		for _, i := range indexes {
			e := in.entries[i]
			if e.Index > f.After && matches(e, f) {
				out = append(out, e)
			}
		}
		return out
	}
	start := 0
	if f.After > 0 {
		start = min(f.After, len(in.entries))
	}
	for _, e := range in.entries[start:] {
		if e.Index <= f.After {
			continue
		}
		if matches(e, f) {
			out = append(out, e)
		}
	}
	return out
}

func (in *Inbox) emailIndexes(address string) []int {
	if address == "" {
		return nil
	}
	if in.emails == nil {
		in.emails = make(map[string][]int)
	}
	for i := in.indexed; i < len(in.entries); i++ {
		e := in.entries[i]
		if e.Kind != KindEmail {
			continue
		}
		for _, field := range []string{"to", "cc", "bcc"} {
			for _, raw := range stringSlice(e.Item[field]) {
				for _, mail := range parseAddresses(raw) {
					ids := in.emails[mail]
					if len(ids) == 0 || ids[len(ids)-1] != i {
						in.emails[mail] = append(ids, i)
					}
				}
			}
		}
	}
	in.indexed = len(in.entries)
	return in.emails[address]
}

func matches(e Entry, f Filter) bool {
	if f.Kind != "" && e.Kind != f.Kind {
		return false
	}
	if f.Service != "" && e.Service != f.Service {
		return false
	}
	if f.To != "" && !matchesTo(e, f.To) {
		return false
	}
	if f.Channel != "" && !matchesChannel(e, f.Channel) {
		return false
	}
	if f.Subject != "" && !matchesSubject(e, f.Subject) {
		return false
	}
	if f.Event != "" && !matchesEvent(e, f.Event) {
		return false
	}
	if f.URL != "" && !matchesURL(e, f.URL) {
		return false
	}
	if f.Text != "" && !matchesText(e, f.Text) {
		return false
	}
	return true
}

func matchesTo(e Entry, want string) bool {
	switch e.Kind {
	case KindEmail:
		target := bareAddress(want)
		if target == "" {
			return false
		}
		for _, field := range []string{"to", "cc", "bcc"} {
			for _, addr := range stringSlice(e.Item[field]) {
				for _, parsed := range parseAddresses(addr) {
					if parsed == target {
						return true
					}
				}
			}
		}
		return false
	case KindSMS:
		to, _ := e.Item["To"].(string)
		return strings.EqualFold(to, want)
	default:
		return false
	}
}

func matchesChannel(e Entry, want string) bool {
	switch e.Kind {
	case KindSlack:
		ch, _ := e.Item["channel"].(string)
		if ch == "" {
			return false
		}
		return normalizeSlackChannel(ch) == normalizeSlackChannel(want)
	case KindSMS:
		ch, _ := e.Item["Channel"].(string)
		return ch != "" && strings.EqualFold(ch, want)
	default:
		return false
	}
}

func matchesSubject(e Entry, want string) bool {
	if e.Kind != KindEmail {
		return false
	}
	subj, _ := e.Item["subject"].(string)
	return strings.Contains(strings.ToLower(subj), strings.ToLower(want))
}

func matchesEvent(e Entry, want string) bool {
	if e.Kind != KindWebhook {
		return false
	}
	ev, _ := e.Item["event"].(string)
	return ev == want
}

func matchesURL(e Entry, want string) bool {
	if e.Kind != KindWebhook {
		return false
	}
	u, _ := e.Item["url"].(string)
	return strings.Contains(u, want)
}

func matchesText(e Entry, want string) bool {
	switch e.Kind {
	case KindEmail:
		for _, k := range []string{"text", "html", "subject"} {
			if s, ok := e.Item[k].(string); ok && strings.Contains(s, want) {
				return true
			}
		}
		return false
	case KindSMS:
		s, _ := e.Item["Body"].(string)
		return strings.Contains(s, want)
	case KindSlack:
		s, _ := e.Item["text"].(string)
		return strings.Contains(s, want)
	case KindWebhook:
		body := e.Item["body"]
		if body == nil {
			return false
		}
		if s, ok := body.(string); ok {
			return strings.Contains(s, want)
		}
		return strings.Contains(encodeJSON(body), want)
	default:
		return false
	}
}

func encodeJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return ""
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

func bareAddress(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if a, err := netmail.ParseAddress(s); err == nil && a.Address != "" {
		return strings.ToLower(strings.TrimSpace(a.Address))
	}
	return strings.ToLower(s)
}

func parseAddresses(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if list, err := netmail.ParseAddressList(s); err == nil && len(list) > 0 {
		out := make([]string, 0, len(list))
		for _, a := range list {
			if a.Address != "" {
				out = append(out, strings.ToLower(strings.TrimSpace(a.Address)))
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return []string{bareAddress(s)}
}

func stringSlice(v any) []string {
	switch v := v.(type) {
	case string:
		return []string{v}
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func normalizeSlackChannel(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) > 1 && s[0] == '#' {
		return s[1:]
	}
	return s
}
