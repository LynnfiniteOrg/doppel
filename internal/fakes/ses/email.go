package ses

import (
	"encoding/json"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailmsg"
)

func EmailV2(body map[string]any) map[string]any {
	content, _ := body["Content"].(map[string]any)
	dest, _ := body["Destination"].(map[string]any)
	var e map[string]any
	if raw, ok := content["Raw"].(map[string]any); ok {
		e = rawEmail(raw["Message"], body["FromEmailAddress"])
		if e == nil {
			return nil
		}
		mailmsg.Envelope(e, destinations(dest))
	} else {
		e = map[string]any{}
		if from, ok := body["FromEmailAddress"].(string); ok {
			e["from"] = strings.Join(mailmsg.FormatAddresses(from), ", ")
		}
		for field, key := range map[string]string{"ToAddresses": "to", "CcAddresses": "cc", "BccAddresses": "bcc"} {
			if list := mailmsg.Addresses(strList(dest[field])...); list != nil {
				e[key] = list
			}
		}
		e["subject"] = nil
		if simple, ok := content["Simple"].(map[string]any); ok {
			subject, _ := simple["Subject"].(map[string]any)
			if s, ok := subject["Data"].(string); ok {
				e["subject"] = s
			}
			b, _ := simple["Body"].(map[string]any)
			for part, key := range map[string]string{"Text": "text", "Html": "html"} {
				p, _ := b[part].(map[string]any)
				if s, ok := p["Data"].(string); ok {
					e[key] = s
				}
			}
			parts(simple, e)
		}
		if t, ok := content["Template"].(map[string]any); ok {
			tmpl := map[string]any{}
			for field, key := range map[string]string{"TemplateName": "name", "TemplateArn": "arn", "TemplateContent": "content"} {
				if v, ok := t[field]; ok && v != nil {
					tmpl[key] = v
				}
			}
			if s, ok := t["TemplateData"].(string); ok {
				tmpl["variables"] = decode(s)
			}
			e["template"] = tmpl
			parts(t, e)
		}
	}
	if list := mailmsg.Addresses(strList(body["ReplyToAddresses"])...); list != nil {
		e["reply_to"] = list
	}
	if tags, ok := body["EmailTags"].([]any); ok && len(tags) > 0 {
		var out []any
		for _, t := range tags {
			tm, _ := t.(map[string]any)
			out = append(out, map[string]any{"name": tm["Name"], "value": tm["Value"]})
		}
		e["tags"] = out
	}
	options := map[string]any{}
	for _, k := range []string{"ConfigurationSetName", "ListManagementOptions", "FeedbackForwardingEmailAddress", "FeedbackForwardingEmailAddressIdentityArn", "FromEmailAddressIdentityArn"} {
		if v, ok := body[k]; ok {
			options[k] = v
		}
	}
	if len(options) > 0 {
		e["options"] = options
	}
	return e
}

func parts(c map[string]any, e map[string]any) {
	if list, ok := c["Headers"].([]any); ok && len(list) > 0 {
		headers := map[string]any{}
		for _, h := range list {
			hm, _ := h.(map[string]any)
			name, _ := hm["Name"].(string)
			if strings.EqualFold(name, "Message-ID") || strings.EqualFold(name, "Date") {
				continue
			}
			switch prev := headers[name].(type) {
			case nil:
				headers[name] = hm["Value"]
			case []any:
				headers[name] = append(prev, hm["Value"])
			default:
				headers[name] = []any{prev, hm["Value"]}
			}
		}
		if len(headers) > 0 {
			e["headers"] = headers
		}
	}
	if list, ok := c["Attachments"].([]any); ok && len(list) > 0 {
		var atts []any
		for _, a := range list {
			am, _ := a.(map[string]any)
			ct, _ := am["ContentType"].(string)
			att := map[string]any{"filename": am["FileName"], "content_type": mailmsg.ContentType(ct), "size": am["Size"], "sha256": am["Sha256"]}
			if s, _ := am["ContentId"].(string); s != "" {
				att["content_id"] = strings.Trim(s, "<>")
			}
			if am["ContentDisposition"] == "INLINE" {
				att["inline"] = true
			}
			atts = append(atts, att)
		}
		e["attachments"] = atts
	}
}

func rawEmail(msg, from any) map[string]any {
	m, ok := msg.(map[string]any)
	if !ok {
		return nil
	}
	e := map[string]any{}
	for k, v := range m {
		e[k] = v
	}
	if _, ok := e["from"]; !ok {
		if s, ok := from.(string); ok && s != "" {
			e["from"] = strings.Join(mailmsg.FormatAddresses(s), ", ")
		}
	}
	if _, ok := e["subject"]; !ok {
		e["subject"] = nil
	}
	return e
}

func decode(s string) any {
	var v any
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return s
	}
	return v
}

func EmailV1(form map[string]any) map[string]any {
	str := func(k string) string { s, _ := form[k].(string); return s }
	action := str("Action")
	var e map[string]any
	if action == "SendRawEmail" {
		e = rawEmail(form["RawMessage.Message"], form["Source"])
		if e == nil {
			return nil
		}
		mailmsg.Envelope(e, bare(members(form, "Destinations")))
	} else if action == "SendEmail" || action == "SendTemplatedEmail" {
		e = map[string]any{"subject": nil}
		if s := str("Source"); s != "" {
			e["from"] = strings.Join(mailmsg.FormatAddresses(s), ", ")
		}
		for list, key := range map[string]string{"Destination.ToAddresses": "to", "Destination.CcAddresses": "cc", "Destination.BccAddresses": "bcc", "ReplyToAddresses": "reply_to"} {
			if v := mailmsg.Addresses(members(form, list)...); v != nil {
				e[key] = v
			}
		}
		if action == "SendEmail" {
			if s, ok := form["Message.Subject.Data"].(string); ok {
				e["subject"] = s
			}
			if s, ok := form["Message.Body.Text.Data"].(string); ok {
				e["text"] = s
			}
			if s, ok := form["Message.Body.Html.Data"].(string); ok {
				e["html"] = s
			}
		} else {
			tmpl := map[string]any{"variables": decode(str("TemplateData"))}
			if s := str("Template"); s != "" {
				tmpl["name"] = s
			}
			if s := str("TemplateArn"); s != "" {
				tmpl["arn"] = s
			}
			e["template"] = tmpl
		}
	} else {
		return nil
	}
	var tags []any
	for i := 1; ; i++ {
		name, ok := form["Tags.member."+itoa(i)+".Name"]
		if !ok {
			break
		}
		tags = append(tags, map[string]any{"name": name, "value": form["Tags.member."+itoa(i)+".Value"]})
	}
	if len(tags) > 0 {
		e["tags"] = tags
	}
	options := map[string]any{}
	for _, k := range []string{"ConfigurationSetName", "ReturnPath", "ReturnPathArn", "SourceArn", "FromArn"} {
		if v, ok := form[k]; ok {
			options[k] = v
		}
	}
	if len(options) > 0 {
		e["options"] = options
	}
	return e
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }
