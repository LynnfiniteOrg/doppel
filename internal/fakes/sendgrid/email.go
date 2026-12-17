package sendgrid

import (
	"sort"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailmsg"
)

func Emails(body map[string]any) []map[string]any {
	ps, _ := body["personalizations"].([]any)
	var out []map[string]any
	for _, p := range ps {
		pm, ok := p.(map[string]any)
		if !ok {
			continue
		}
		out = append(out, email(body, pm))
	}
	return out
}

func email(body, p map[string]any) map[string]any {
	e := map[string]any{}
	from := body["from"]
	if v, ok := p["from"]; ok {
		from = v
	}
	if a, ok := address(from); ok {
		e["from"] = a
	}
	for _, field := range []string{"to", "cc", "bcc"} {
		if list := addresses(p[field]); list != nil {
			e[field] = list
		}
	}
	if v, ok := body["reply_to"]; ok {
		if a, ok := address(v); ok {
			e["reply_to"] = []any{a}
		}
	}
	if list := addresses(body["reply_to_list"]); list != nil {
		e["reply_to"] = list
	}
	subs, _ := p["substitutions"].(map[string]any)
	sub := substituter(subs)
	subject, hasSubject := body["subject"].(string)
	if s, ok := p["subject"].(string); ok && s != "" {
		subject, hasSubject = s, true
	}
	if hasSubject {
		e["subject"] = sub(subject)
	} else {
		e["subject"] = nil
	}
	content, _ := body["content"].([]any)
	for _, c := range content {
		cm, _ := c.(map[string]any)
		t, _ := cm["type"].(string)
		v, _ := cm["value"].(string)
		if key := map[string]string{"text/plain": "text", "text/html": "html", "text/x-amp-html": "amp_html"}[strings.ToLower(t)]; key != "" {
			e[key] = sub(v)
		}
	}
	headers := merge(body["headers"], p["headers"])
	for k, v := range headers {
		if strings.EqualFold(k, "Message-ID") || strings.EqualFold(k, "Date") {
			delete(headers, k)
			continue
		}
		if s, ok := v.(string); ok {
			headers[k] = sub(s)
		}
	}
	if len(headers) > 0 {
		e["headers"] = headers
	}
	if cats, ok := body["categories"].([]any); ok && len(cats) > 0 {
		e["tags"] = cats
	}
	if args := merge(body["custom_args"], p["custom_args"]); len(args) > 0 {
		e["metadata"] = args
	}
	sendAt, ok := body["send_at"]
	if v, has := p["send_at"]; has {
		sendAt, ok = v, true
	}
	if ok {
		if t, valid := unix(sendAt); valid {
			e["scheduled_at"] = t.UTC().Format(time.RFC3339)
		}
	}
	if id, ok := body["template_id"].(string); ok {
		t := map[string]any{"id": id}
		if v, ok := p["dynamic_template_data"]; ok {
			t["variables"] = v
		}
		if len(subs) > 0 {
			t["substitutions"] = subs
		}
		e["template"] = t
	}
	options := map[string]any{}
	for _, k := range []string{"asm", "batch_id", "ip_pool_name", "tracking_settings"} {
		if v, ok := body[k]; ok {
			options[k] = v
		}
	}
	if settings, ok := body["mail_settings"].(map[string]any); ok {
		rest := map[string]any{}
		for k, v := range settings {
			if k != "sandbox_mode" {
				rest[k] = v
			}
		}
		if len(rest) > 0 {
			options["mail_settings"] = rest
		}
	}
	if len(options) > 0 {
		e["options"] = options
	}
	if list, ok := body["attachments"].([]any); ok && len(list) > 0 {
		var atts []any
		for _, a := range list {
			m, _ := a.(map[string]any)
			ct, _ := m["type"].(string)
			att := map[string]any{"size": m["size"], "sha256": m["sha256"], "content_type": mailmsg.ContentType(ct)}
			if s, ok := m["filename"].(string); ok {
				att["filename"] = s
			}
			if s, ok := m["content_id"].(string); ok && s != "" {
				att["content_id"] = s
			}
			if m["disposition"] == "inline" {
				att["inline"] = true
			}
			atts = append(atts, att)
		}
		e["attachments"] = atts
	}
	return e
}

func addresses(v any) []any {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	var out []any
	for _, x := range list {
		if a, ok := address(x); ok {
			out = append(out, a)
		}
	}
	return out
}

func merge(a, b any) map[string]any {
	out := map[string]any{}
	for _, v := range []any{a, b} {
		if m, ok := v.(map[string]any); ok {
			for k, x := range m {
				out[k] = x
			}
		}
	}
	return out
}

func substituter(subs map[string]any) func(string) string {
	if len(subs) == 0 {
		return func(s string) string { return s }
	}
	keys := make([]string, 0, len(subs))
	for k := range subs {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	var pairs []string
	for _, k := range keys {
		if v, ok := subs[k].(string); ok && k != "" {
			pairs = append(pairs, k, v)
		}
	}
	r := strings.NewReplacer(pairs...)
	return r.Replace
}
