package mailgun

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailmsg"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

var (
	suppressionsPath = regexp.MustCompile(`^/v3/([^/]+)/(bounces|complaints|unsubscribes)$`)
	suppressionPath  = regexp.MustCompile(`^/v3/([^/]+)/(bounces|complaints|unsubscribes)/([^/]+)$`)
)

type suppression struct {
	Address   string   `json:"address"`
	Code      string   `json:"code,omitempty"`
	Error     string   `json:"error,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	CreatedAt string   `json:"created_at"`
}

var table = map[string]struct{ added, removed string }{
	"bounces":      {"Address has been added to the bounces table", "Bounced address has been removed"},
	"complaints":   {"Address has been added to the complaints table", "Spam complaint has been removed"},
	"unsubscribes": {"Address has been added to the unsubscribes table", "Unsubscribe event has been removed"},
}

var suppressionFailures = map[string]struct {
	reason      string
	code        int
	description string
}{
	"bounces":      {"suppress-bounce", 605, "Not delivering to previously bounced address"},
	"complaints":   {"suppress-complaint", 607, "Not delivering to a user who marked your messages as spam"},
	"unsubscribes": {"suppress-unsubscribe", 606, "Not delivering to unsubscribed address"},
}

func (f *Fake) suppressedBy(domain, rcpt string, tags []any) string {
	byType := f.data.Suppressions[domain]
	for _, kind := range []string{"bounces", "complaints"} {
		if byType[kind][rcpt] != nil {
			return kind
		}
	}
	if u := byType["unsubscribes"][rcpt]; u != nil {
		for _, t := range u.Tags {
			if t == "*" {
				return "unsubscribes"
			}
			for _, mt := range tags {
				if mt == t {
					return "unsubscribes"
				}
			}
		}
	}
	return ""
}

func (s *suppression) view(kind string) map[string]any {
	out := map[string]any{"address": s.Address, "created_at": s.CreatedAt}
	switch kind {
	case "bounces":
		out["code"], out["error"] = s.Code, s.Error
	case "unsubscribes":
		out["tags"] = s.Tags
	}
	return out
}

func notFound(kind string) (int, any, any) {
	return 404, map[string]any{"message": "Address not found in " + kind + " table"}, nil
}

func (f *Fake) suppression(r *http.Request) (int, any, any) {
	if m := suppressionPath.FindStringSubmatch(r.URL.Path); m != nil {
		domain, kind := m[1], m[2]
		address, err := url.PathUnescape(m[3])
		if err != nil {
			address = m[3]
		}
		address = strings.ToLower(address)
		f.mu.Lock()
		defer f.mu.Unlock()
		s := f.data.Suppressions[domain][kind][address]
		switch r.Method {
		case "GET":
			if s == nil {
				return notFound(kind)
			}
			return 200, s.view(kind), nil
		case "DELETE":
			if s == nil {
				return notFound(kind)
			}
			delete(f.data.Suppressions[domain][kind], address)
			return 200, map[string]any{"address": address, "message": table[kind].removed}, nil
		}
	}
	if m := suppressionsPath.FindStringSubmatch(r.URL.Path); m != nil && r.Method == "POST" {
		return f.addSuppression(r, m[1], m[2])
	}
	return 404, map[string]any{"message": fmt.Sprintf("doppel's fake Mailgun does not support %s %s", r.Method, r.URL.Path)}, nil
}

func (f *Fake) addSuppression(r *http.Request, domain, kind string) (int, any, any) {
	if media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); media == "application/json" {
		raw, err := io.ReadAll(io.LimitReader(r.Body, BodyLimit))
		var list []map[string]any
		if err != nil || json.Unmarshal(raw, &list) != nil {
			return 400, map[string]any{"message": "Request body is not a valid JSON list"}, record.Body("application/json", raw)
		}
		request := record.Body("application/json", raw)
		if len(list) > 1000 {
			return 400, map[string]any{"message": "Too many addresses: max 1000"}, request
		}
		for _, item := range list {
			form := map[string]any{}
			for k, v := range item {
				switch v := v.(type) {
				case string:
					form[k] = v
				case []any:
					if k == "tags" {
						form["tag"] = v
						continue
					}
					form[k] = fmt.Sprint(v)
				default:
					form[k] = fmt.Sprint(v)
				}
			}
			if status, out, _ := f.addOne(domain, kind, form); status != 200 {
				return status, out, request
			}
		}
		return 200, map[string]any{"message": fmt.Sprintf("%d addresses have been added to the %s table", len(list), kind)}, request
	}
	form, _, e := readForm(r, false)
	if e != nil {
		return e.status, map[string]any{"message": e.msg}, nil
	}
	return f.addOne(domain, kind, form)
}

func (f *Fake) addOne(domain, kind string, form map[string]any) (int, any, any) {
	allowed := map[string]bool{"address": true, "created_at": true}
	switch kind {
	case "bounces":
		allowed["code"], allowed["error"] = true, true
	case "unsubscribes":
		allowed["tag"] = true
	}
	for k := range form {
		if !allowed[k] {
			return 400, map[string]any{"message": fmt.Sprintf("doppel's fake Mailgun does not support the parameter %q", k)}, form
		}
	}
	address, _ := value(form, "address")
	if mailmsg.Bare(address) == "" {
		return 400, map[string]any{"message": "'address' parameter is not a valid address"}, form
	}
	s := &suppression{Address: mailmsg.Bare(address), CreatedAt: f.clock().UTC().Format(time.RFC1123)}
	if v, ok := value(form, "created_at"); ok {
		s.CreatedAt = v
	}
	if kind == "bounces" {
		s.Code, s.Error = "550", ""
		if v, ok := value(form, "code"); ok {
			s.Code = v
		}
		if v, ok := value(form, "error"); ok {
			s.Error = v
		}
	}
	if kind == "unsubscribes" {
		s.Tags = values(form, "tag")
		if len(s.Tags) == 0 {
			s.Tags = []string{"*"}
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.data.Suppressions == nil {
		f.data.Suppressions = map[string]map[string]map[string]*suppression{}
	}
	if f.data.Suppressions[domain] == nil {
		f.data.Suppressions[domain] = map[string]map[string]*suppression{}
	}
	if f.data.Suppressions[domain][kind] == nil {
		f.data.Suppressions[domain][kind] = map[string]*suppression{}
	}
	f.data.Suppressions[domain][kind][s.Address] = s
	return 200, map[string]any{"address": s.Address, "message": table[kind].added}, form
}
