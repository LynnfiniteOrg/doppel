package mailgun

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/mail"
	"net/textproto"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailmsg"
)

var options = map[string]bool{
	"tag": true, "deliverytime": true, "deliverytime-optimize-period": true, "time-zone-localize": true,
	"dkim": true, "secondary-dkim": true, "secondary-dkim-public": true, "testmode": true,
	"tracking": true, "tracking-clicks": true, "tracking-opens": true, "tracking-pixel-location-top": true,
	"require-tls": true, "skip-verification": true, "sending-ip": true, "sending-ip-pool": true,
	"archive-to": true, "suppress-headers": true,
}

var fields = map[string]bool{
	"from": true, "to": true, "cc": true, "bcc": true, "subject": true, "text": true, "html": true,
	"amp-html": true, "attachment": true, "inline": true, "template": true, "recipient-variables": true,
	"t:version": true, "t:text": true, "t:variables": true,
}

var mimeFields = map[string]bool{"to": true, "message": true, "recipient-variables": true, "template": true, "t:version": true, "t:text": true, "t:variables": true}

const maxRecipients = 1000
const maxTags = 10

func values(form map[string]any, key string) []string {
	switch v := form[key].(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func value(form map[string]any, key string) (string, bool) {
	vs := values(form, key)
	if len(vs) == 0 {
		return "", false
	}
	return vs[len(vs)-1], true
}

func decodeJSON(s string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("trailing data")
	}
	return v, nil
}

func deliveryTime(s string) (time.Time, error) {
	for _, layout := range []string{time.RFC1123Z, time.RFC1123, "Mon, 2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04:05 MST"} {
		if t, err := time.Parse(layout, strings.TrimSpace(s)); err == nil {
			return t, nil
		}
	}
	return mail.ParseDate(s)
}

func validate(form map[string]any, isMIME bool) *apiError {
	keys := make([]string, 0, len(form))
	for k := range form {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		known := fields[k]
		if isMIME {
			known = mimeFields[k]
		}
		switch {
		case known, strings.HasPrefix(k, "h:") && len(k) > 2, strings.HasPrefix(k, "v:") && len(k) > 2:
		case strings.HasPrefix(k, "o:") && options[k[2:]]:
		default:
			return badRequest(fmt.Sprintf("doppel's fake Mailgun does not support the parameter %q", k))
		}
	}
	if !isMIME {
		if _, ok := value(form, "from"); !ok {
			return badRequest("'from' parameter is missing")
		}
		if from, _ := value(form, "from"); !mailmsg.ValidAddresses(from) {
			return badRequest("'from' parameter is not a valid address. please check documentation")
		}
	}
	to := values(form, "to")
	if len(to) == 0 {
		return badRequest("'to' parameter is missing")
	}
	n := 0
	for _, field := range []string{"to", "cc", "bcc"} {
		for _, v := range values(form, field) {
			if !mailmsg.ValidAddresses(v) {
				return badRequest(fmt.Sprintf("'%s' parameter is not a valid address. please check documentation", field))
			}
			n += len(mailmsg.Addresses(v))
		}
	}
	if n > maxRecipients {
		return badRequest(fmt.Sprintf("Too many recipients: max %d", maxRecipients))
	}
	if isMIME {
		if _, ok := form["message"].(map[string]any); !ok {
			return badRequest("'message' parameter is missing")
		}
	} else {
		_, text := value(form, "text")
		_, html := value(form, "html")
		_, amp := value(form, "amp-html")
		_, tmpl := value(form, "template")
		if !text && !html && !amp && !tmpl {
			return badRequest("Need at least one of 'text', 'html', 'amp-html' or 'template' parameters specified")
		}
	}
	if rv, ok := value(form, "recipient-variables"); ok {
		if v, err := decodeJSON(rv); err != nil {
			return badRequest("recipient-variables parameter is not a valid JSON")
		} else {
			vars, isMap := v.(map[string]any)
			if !isMap {
				return badRequest("recipient-variables parameter is not a valid JSON")
			}
			for _, mine := range vars {
				if _, ok := mine.(map[string]any); !ok {
					return badRequest("doppel's fake Mailgun needs recipient-variables to map each address to an object of variables")
				}
			}
		}
	}
	if tv, ok := value(form, "t:variables"); ok {
		v, err := decodeJSON(tv)
		if _, ok := v.(map[string]any); err != nil || !ok {
			return badRequest("t:variables parameter is not a valid JSON")
		}
	}
	for _, k := range []string{"testmode", "tracking", "tracking-opens", "tracking-clicks"} {
		if v, ok := value(form, "o:"+k); ok {
			switch strings.ToLower(v) {
			case "yes", "no", "true", "false":
			case "htmlonly":
				if k == "tracking-clicks" {
					continue
				}
				fallthrough
			default:
				return badRequest(fmt.Sprintf("Invalid o:%s value: %s", k, v))
			}
		}
	}
	if _, ok := form["t:version"]; ok {
		if _, tmpl := form["template"]; !tmpl {
			return badRequest("t:version parameter requires the template parameter")
		}
	}
	if len(values(form, "o:tag")) > maxTags {
		return badRequest(fmt.Sprintf("Too many tags: max %d", maxTags))
	}
	if dt, ok := value(form, "o:deliverytime"); ok {
		if _, err := deliveryTime(dt); err != nil {
			return badRequest("o:deliverytime parameter is not a valid RFC 2822 date: " + dt)
		}
	}
	return nil
}

func common(form map[string]any, email map[string]any) {
	headers := map[string]any{}
	if h, ok := email["headers"].(map[string]any); ok {
		headers = h
	}
	var tags []any
	opts := map[string]any{}
	metadata := map[string]any{}
	keys := make([]string, 0, len(form))
	for k := range form {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		vs := values(form, k)
		one := any(nil)
		if len(vs) == 1 {
			one = vs[0]
		} else if len(vs) > 1 {
			one = mailmsg.Strs(vs)
		}
		switch {
		case strings.HasPrefix(k, "h:"):
			name := k[2:]
			if providerHeader(name) {
				continue
			}
			if strings.EqualFold(name, "Reply-To") {
				email["reply_to"] = mailmsg.Addresses(vs...)
				continue
			}
			headers[name] = one
		case strings.HasPrefix(k, "v:"):
			metadata[k[2:]] = one
		case k == "o:tag":
			tags = append(tags, mailmsg.Strs(vs)...)
		case k == "o:deliverytime":
			if t, err := deliveryTime(vs[len(vs)-1]); err == nil {
				email["scheduled_at"] = t.UTC().Format(time.RFC3339)
			} else {
				email["scheduled_at"] = vs[len(vs)-1]
			}
		case strings.HasPrefix(k, "o:"):
			opts[k[2:]] = vs[len(vs)-1]
		}
	}
	if len(headers) > 0 {
		email["headers"] = headers
	}
	if len(tags) > 0 {
		email["tags"] = tags
	}
	if len(opts) > 0 {
		email["options"] = opts
	}
	if len(metadata) > 0 {
		email["metadata"] = metadata
	}
	if name, ok := value(form, "template"); ok {
		t := map[string]any{"name": name}
		if v, ok := value(form, "t:version"); ok {
			t["version"] = v
		}
		if v, ok := value(form, "t:text"); ok {
			t["text"] = v
		}
		if v, ok := value(form, "t:variables"); ok {
			if decoded, err := decodeJSON(v); err == nil {
				t["variables"] = decoded
			} else {
				t["variables"] = v
			}
		}
		email["template"] = t
	}
	var attachments []any
	if a, ok := email["attachments"].([]any); ok {
		attachments = append(attachments, a...)
	}
	for _, field := range []string{"attachment", "inline"} {
		if list, ok := form[field].([]any); ok {
			attachments = append(attachments, list...)
		}
	}
	if len(attachments) > 0 {
		email["attachments"] = attachments
	}
}

func providerHeader(name string) bool {
	return strings.EqualFold(name, "Message-Id") || strings.EqualFold(name, "Date")
}

func sentHeaders(form map[string]any) map[string]string {
	out := map[string]string{}
	for k := range form {
		if strings.HasPrefix(k, "h:") && providerHeader(k[2:]) {
			if v, ok := value(form, k); ok {
				out[textproto.CanonicalMIMEHeaderKey(k[2:])] = v
			}
		}
	}
	return out
}

func Emails(form map[string]any) []map[string]any {
	email := map[string]any{}
	if from, ok := value(form, "from"); ok {
		email["from"] = strings.Join(mailmsg.FormatAddresses(from), ", ")
	}
	for _, field := range []string{"to", "cc", "bcc"} {
		if list := mailmsg.Addresses(values(form, field)...); list != nil {
			email[field] = list
		}
	}
	if s, ok := value(form, "subject"); ok {
		email["subject"] = s
	} else {
		email["subject"] = nil
	}
	for field, key := range map[string]string{"text": "text", "html": "html", "amp-html": "amp_html"} {
		if s, ok := value(form, field); ok {
			email[key] = s
		}
	}
	common(form, email)
	return batch(form, email)
}

func MIMEEmails(form map[string]any) []map[string]any {
	msg, ok := form["message"].(map[string]any)
	if !ok {
		return nil
	}
	email := copyMap(msg)
	if h, ok := msg["headers"].(map[string]any); ok {
		email["headers"] = copyMap(h)
	}
	if _, malformed := email["malformed"]; !malformed {
		named := map[string]bool{}
		for _, field := range []string{"to", "cc"} {
			if list, ok := email[field].([]any); ok {
				for _, v := range list {
					if s, ok := v.(string); ok {
						named[mailmsg.Bare(s)] = true
					}
				}
			}
		}
		var bcc []any
		for _, r := range mailmsg.Addresses(values(form, "to")...) {
			if !named[mailmsg.Bare(r.(string))] {
				bcc = append(bcc, r)
			}
		}
		if len(bcc) > 0 {
			email["bcc"] = bcc
		} else {
			delete(email, "bcc")
		}
	}
	if _, ok := email["subject"]; !ok {
		email["subject"] = nil
	}
	common(form, email)
	return batch(form, email)
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func batch(form map[string]any, email map[string]any) []map[string]any {
	rv, ok := value(form, "recipient-variables")
	if !ok {
		return []map[string]any{email}
	}
	decoded, err := decodeJSON(rv)
	vars, _ := decoded.(map[string]any)
	if err != nil || vars == nil {
		return []map[string]any{email}
	}
	byAddress := map[string]any{}
	for k, v := range vars {
		byAddress[strings.ToLower(strings.TrimSpace(k))] = v
	}
	var out []map[string]any
	for _, r := range mailmsg.Addresses(values(form, "to")...) {
		one := copyMap(email)
		one["to"] = []any{r}
		mine, _ := byAddress[mailmsg.Bare(r.(string))].(map[string]any)
		if mine == nil {
			mine = map[string]any{}
		}
		one["recipient_variables"] = mine
		for _, k := range []string{"reply_to", "subject", "text", "html", "amp_html", "headers", "metadata"} {
			if v, ok := one[k]; ok && v != nil {
				one[k] = substitute(v, mine)
			}
		}
		if replies, ok := one["reply_to"].([]any); ok {
			var vs []string
			for _, v := range replies {
				vs = append(vs, v.(string))
			}
			one["reply_to"] = mailmsg.Addresses(vs...)
		}
		out = append(out, one)
	}
	return out
}

var recipientVar = regexp.MustCompile(`%recipient\.([^%\s]+)%`)

func recipientValue(x any) string {
	switch x := x.(type) {
	case string:
		return x
	case nil:
		return ""
	case json.Number:
		return x.String()
	default:
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		enc.Encode(x)
		return strings.TrimSpace(b.String())
	}
}

func substitute(v any, vars map[string]any) any {
	switch v := v.(type) {
	case string:
		match := recipientVar.FindStringSubmatchIndex(v)
		if match == nil {
			return v
		}
		var out strings.Builder
		out.Grow(len(v))
		for match != nil {
			out.WriteString(v[:match[0]])
			if x, ok := vars[v[match[2]:match[3]]]; ok {
				out.WriteString(recipientValue(x))
			} else {
				out.WriteString(v[match[0]:match[1]])
			}
			v = v[match[1]:]
			match = recipientVar.FindStringSubmatchIndex(v)
		}
		out.WriteString(v)
		return out.String()
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = substitute(x, vars)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = substitute(x, vars)
		}
		return out
	}
	return v
}
