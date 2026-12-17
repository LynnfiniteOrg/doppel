package postmark

import (
	"fmt"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailmsg"
)

func Emails(path string, request, response any) []map[string]any {
	var messages, results []any
	switch path {
	case "/email", "/email/withTemplate":
		messages, results = []any{request}, []any{response}
	case "/email/batch":
		messages, _ = request.([]any)
		results, _ = response.([]any)
	case "/email/batchWithTemplates":
		obj, _ := request.(map[string]any)
		messages, _ = obj["Messages"].([]any)
		results, _ = response.([]any)
	}
	var out []map[string]any
	for i, msg := range messages {
		if i >= len(results) {
			break
		}
		res, _ := results[i].(map[string]any)
		m, ok := msg.(map[string]any)
		if !ok || fmt.Sprint(res["ErrorCode"]) != "0" || res["MessageID"] == testMessageID {
			continue
		}
		out = append(out, email(m))
	}
	return out
}

func email(m map[string]any) map[string]any {
	e := map[string]any{}
	str := func(k string) string { s, _ := m[k].(string); return s }
	if from := str("From"); from != "" {
		e["from"] = strings.Join(mailmsg.FormatAddresses(from), ", ")
	}
	for field, key := range map[string]string{"To": "to", "Cc": "cc", "Bcc": "bcc", "ReplyTo": "reply_to"} {
		if list := mailmsg.Addresses(str(field)); list != nil {
			e[key] = list
		}
	}
	if s, ok := m["Subject"].(string); ok {
		e["subject"] = s
	} else {
		e["subject"] = nil
	}
	if s := str("TextBody"); s != "" {
		e["text"] = s
	}
	if s := str("HtmlBody"); s != "" {
		e["html"] = s
	}
	if list, ok := m["Headers"].([]any); ok && len(list) > 0 {
		headers := map[string]any{}
		for _, h := range list {
			hm, _ := h.(map[string]any)
			name, _ := hm["Name"].(string)
			if strings.EqualFold(name, "Message-ID") || strings.EqualFold(name, "Date") {
				continue
			}
			value := hm["Value"]
			switch prev := headers[name].(type) {
			case nil:
				headers[name] = value
			case []any:
				headers[name] = append(prev, value)
			default:
				headers[name] = []any{prev, value}
			}
		}
		if len(headers) > 0 {
			e["headers"] = headers
		}
	}
	if s := str("Tag"); s != "" {
		e["tags"] = []any{s}
	}
	if md, ok := m["Metadata"].(map[string]any); ok && len(md) > 0 {
		e["metadata"] = md
	}
	options := map[string]any{}
	for _, k := range []string{"TrackOpens", "TrackLinks", "MessageStream", "InlineCss"} {
		if v, ok := m[k]; ok {
			options[k] = v
		}
	}
	if len(options) > 0 {
		e["options"] = options
	}
	if _, ok := m["TemplateModel"]; ok {
		t := map[string]any{"variables": m["TemplateModel"]}
		if v, ok := m["TemplateId"]; ok && v != nil {
			t["id"] = v
		}
		if v, ok := m["TemplateAlias"].(string); ok && v != "" {
			t["alias"] = v
		}
		e["template"] = t
	}
	if list, ok := m["Attachments"].([]any); ok && len(list) > 0 {
		var atts []any
		for _, a := range list {
			am, _ := a.(map[string]any)
			ct, _ := am["ContentType"].(string)
			att := map[string]any{"filename": am["Name"], "content_type": mailmsg.ContentType(ct), "size": am["Size"], "sha256": am["Sha256"]}
			if s, _ := am["ContentID"].(string); s != "" {
				att["content_id"] = strings.TrimPrefix(s, "cid:")
				att["inline"] = true
			}
			if am["Disposition"] == "inline" {
				att["inline"] = true
			}
			atts = append(atts, att)
		}
		e["attachments"] = atts
	}
	return e
}
