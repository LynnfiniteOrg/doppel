package mailgun

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/textproto"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailmsg"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
)

const WebhookSigningKey = "doppel-fake-mailgun-webhook-signing-key"

const wrongKey = "doppel-fake-mailgun-not-the-signing-key"

var (
	storedPath     = regexp.MustCompile(`^/v3/domains/([^/]+)/messages/([^/]+)$`)
	attachmentPath = regexp.MustCompile(`^/v3/domains/([^/]+)/messages/([^/]+)/attachments/(\d+)$`)
)

type storedMessage struct {
	Domain      string              `json:"domain"`
	Recipient   string              `json:"recipient"`
	Sender      string              `json:"sender"`
	From        string              `json:"from"`
	Subject     string              `json:"subject"`
	Fields      [][2]string         `json:"fields"`
	Raw         []byte              `json:"raw"`
	Attachments []*storedAttachment `json:"attachments,omitempty"`
}

type storedAttachment struct {
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	Data        []byte `json:"data"`
}

func Sign(key, timestamp, token string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(timestamp + token))
	return hex.EncodeToString(mac.Sum(nil))
}

func (f *Fake) SetInbound(hooks *webhook.Queue, path, dir string) {
	f.hooks, f.inboundPath, f.dir = hooks, path, dir
}

func (f *Fake) SetApp(url string, transport http.RoundTripper) { f.app.Set(url, transport) }

func (f *Fake) control(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case mailmsg.InboundPath:
		f.inbound(w, r)
	case mailmsg.SentPath:
		mailmsg.WriteSent(w, r, f.sent())
	default:
		mailmsg.ControlError(w, 404, fmt.Sprintf("doppel's fake Mailgun has no %s (%s, %s)", r.URL.Path, mailmsg.InboundPath, mailmsg.SentPath))
	}
}

func (f *Fake) inbound(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		mailmsg.ControlError(w, 405, "POST "+mailmsg.InboundPath+" delivers an email to the app")
		return
	}
	body, err := mailmsg.ReadControl(r, BodyLimit)
	if err != nil {
		mailmsg.ControlError(w, 413, err.Error())
		return
	}
	in, err := mailmsg.DecodeInbound(body, "Mailgun", f.dir, "action")
	if err != nil {
		mailmsg.ControlError(w, 400, err.Error())
		return
	}
	where := in.Path
	if where == "" {
		where = f.inboundPath
	}
	if where == "" {
		mailmsg.ControlError(w, 400, `give the "path" on the app to deliver to, or set fakes.mailgun.inbound_path`)
		return
	}
	action := in.Action
	if action == "" {
		action = "forward"
	}
	if action != "forward" && action != "store" {
		mailmsg.ControlError(w, 400, fmt.Sprintf("doppel's fake Mailgun does not support the route action %q (forward, store)", action))
		return
	}
	if action == "forward" && strings.HasSuffix(where, "json") {
		mailmsg.ControlError(w, 400, "doppel's fake Mailgun does not support forwarding as JSON (a URL ending in json); forward to another URL, or one ending in mime")
		return
	}
	if in.HTML != "" && in.Text == "" {
		mailmsg.ControlError(w, 400, "doppel's fake Mailgun does not make body-plain from the html, as Mailgun does: give the text too")
		return
	}
	target, _, err := f.app.Target(where)
	if err != nil {
		mailmsg.ControlError(w, 400, err.Error())
		return
	}
	recipient, sender := in.EnvelopeRecipient(), in.EnvelopeSender()
	domain := mailmsg.Domain(recipient)

	f.mu.Lock()
	f.data.InboundCounter++
	n := f.data.InboundCounter
	built := in.Build(f.clock(), fmt.Sprintf("<doppel-inbound-%d@%s>", n, mailmsg.Domain(sender)))
	timestamp := strconv.FormatInt(f.clock().Unix(), 10)
	token := fmt.Sprintf("doppel%044d", n)
	key := WebhookSigningKey
	if in.BadSignature {
		key = wrongKey
	}
	signature := Sign(key, timestamp, token)

	headersJSON := mailmsg.JSON(pairs(built.Headers))
	cids := map[string]string{}
	for i, a := range in.Attachments {
		if a.ContentID != "" {
			cids["<"+a.ContentID+">"] = "attachment-" + strconv.Itoa(i+1)
		}
	}
	cidJSON := mailmsg.JSON(cids)

	fields := [][2]string{{"recipient", recipient}, {"sender", sender}, {"from", in.From}, {"subject", in.Subject}}
	var files []mailmsg.FormFile
	extra := map[string]any{"message_id": built.MessageID, "token": token}
	mime := strings.HasSuffix(where, "mime")
	switch {
	case action == "store":
		storageKey := fmt.Sprintf("doppelstored%012d", n)
		messageURL := fmt.Sprintf("%s/v3/domains/%s/messages/%s", f.baseURL(r), domain, storageKey)
		var list []any
		stored := &storedMessage{Domain: domain, Recipient: recipient, Sender: sender, From: in.From, Subject: in.Subject, Raw: built.Raw}
		for i, a := range in.Attachments {
			list = append(list, map[string]any{"url": fmt.Sprintf("%s/attachments/%d", messageURL, i), "content-type": a.ContentType, "name": a.Filename, "size": len(a.Data)})
			stored.Attachments = append(stored.Attachments, &storedAttachment{a.Filename, a.ContentType, a.Data})
		}
		if list == nil {
			list = []any{}
		}
		attachmentsJSON := mailmsg.JSON(list)
		fields = append([][2]string{{"domain", domain}}, fields...)
		fields = append(fields, parsed(in, true)...)
		fields = append(fields, [2]string{"attachments", attachmentsJSON}, [2]string{"message-url", messageURL},
			[2]string{"message-headers", headersJSON}, [2]string{"content-id-map", cidJSON})
		stored.Fields = append([][2]string{}, fields...)
		if f.data.Stored == nil {
			f.data.Stored = map[string]*storedMessage{}
		}
		f.data.Stored[storageKey] = stored
		extra["storage_key"], extra["message_url"] = storageKey, messageURL
	case mime:
		fields = append(fields, [2]string{"body-mime", string(built.Raw)})
		fields = append(fields, parsed(in, false)...)
		fields = append(fields, [2]string{"message-headers", headersJSON})
		fields = append(fields, headerParams(built.Headers, fields)...)
	default:
		fields = append(fields, parsed(in, true)...)
		fields = append(fields, [2]string{"message-headers", headersJSON})
		fields = append(fields, headerParams(built.Headers, fields)...)
		if len(in.Attachments) > 0 {
			fields = append(fields, [2]string{"content-id-map", cidJSON}, [2]string{"attachment-count", strconv.Itoa(len(in.Attachments))})
			for i, a := range in.Attachments {
				files = append(files, mailmsg.FormFile{Field: "attachment-" + strconv.Itoa(i+1), Filename: a.Filename, ContentType: a.ContentType, Data: a.Data})
			}
		}
	}
	fields = append(fields, [2]string{"timestamp", timestamp}, [2]string{"token", token}, [2]string{"signature", signature})
	f.mu.Unlock()

	header := http.Header{}
	var payload []byte
	if len(in.Attachments) > 0 && !mime {
		var ctype string
		payload, ctype = mailmsg.Form(built.MessageID, fields, files)
		header.Set("Content-Type", ctype)
	} else {
		payload = []byte(encodeOrdered(fields))
		header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	recorded := mailmsg.RecordForm(fields, files)
	if raw, ok := recorded["body-mime"].(string); ok {
		email, _ := mailmsg.Parse([]byte(raw), []string{recipient})
		recorded["body-mime"] = email
	}
	res := f.app.Deliver(f.hooks, f.rec, mailmsg.Delivery{Service: service, Target: target, Header: header, Body: payload, Recorded: recorded})
	mailmsg.Delivered(w, res, extra)
}

func parsed(in *mailmsg.Inbound, body bool) [][2]string {
	var out [][2]string
	if body {
		out = append(out, [2]string{"body-plain", in.Text})
		if in.HTML != "" {
			out = append(out, [2]string{"body-html", in.HTML})
		}
	}
	out = append(out, [2]string{"stripped-text", in.Stripped()}, [2]string{"stripped-signature", in.StrippedSignature})
	if in.HTML != "" {
		out = append(out, [2]string{"stripped-html", in.StrippedHTMLOrFull()})
	}
	return out
}

func headerParams(headers []mailmsg.Header, taken [][2]string) [][2]string {
	seen := map[string]bool{}
	for _, kv := range taken {
		seen[kv[0]] = true
	}
	var out [][2]string
	for _, h := range headers {
		name := textproto.CanonicalMIMEHeaderKey(h.Name)
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, [2]string{name, h.Value})
	}
	return out
}

func pairs(headers []mailmsg.Header) [][2]string {
	out := make([][2]string, len(headers))
	for i, h := range headers {
		out[i] = [2]string{h.Name, h.Value}
	}
	return out
}

func encodeOrdered(fields [][2]string) string {
	parts := make([]string, len(fields))
	for i, kv := range fields {
		parts[i] = url.QueryEscape(kv[0]) + "=" + url.QueryEscape(kv[1])
	}
	return strings.Join(parts, "&")
}

func (f *Fake) baseURL(r *http.Request) string { return strings.TrimSuffix(f.url(r), "/") }

func (f *Fake) storedRoute(r *http.Request) (status int, out any, raw []byte, ctype string, ok bool) {
	if m := attachmentPath.FindStringSubmatch(r.URL.Path); m != nil && r.Method == "GET" {
		f.mu.Lock()
		defer f.mu.Unlock()
		s := f.data.Stored[m[2]]
		i, _ := strconv.Atoi(m[3])
		if s == nil || s.Domain != m[1] || i >= len(s.Attachments) {
			return 404, map[string]any{"message": "Message not found"}, nil, "", true
		}
		a := s.Attachments[i]
		return 200, mailmsg.Attachment(a.Name, a.ContentType, a.Data), a.Data, a.ContentType, true
	}
	m := storedPath.FindStringSubmatch(r.URL.Path)
	if m == nil || r.Method != "GET" {
		return 0, nil, nil, "", false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.data.Stored[m[2]]
	if s == nil || s.Domain != m[1] {
		return 404, map[string]any{"message": "Message not found"}, nil, "", true
	}
	if strings.Contains(r.Header.Get("Accept"), "message/rfc2822") {
		return 200, map[string]any{"recipient": s.Recipient, "sender": s.Sender, "from": s.From, "subject": s.Subject, "body-mime": string(s.Raw)}, nil, "", true
	}
	msg := map[string]any{"recipients": s.Recipient}
	for _, kv := range s.Fields {
		switch kv[0] {
		case "domain", "message-url":
			continue
		case "attachments", "message-headers", "content-id-map":
			var v any
			json.Unmarshal([]byte(kv[1]), &v)
			msg[kv[0]] = v
		default:
			msg[kv[0]] = kv[1]
		}
	}
	return 200, msg, nil, "", true
}

func (f *Fake) sent() []mailmsg.SentEmail {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := make([]string, 0, len(f.data.Messages))
	for id := range f.data.Messages {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return messageOrder(ids[i]) < messageOrder(ids[j]) })
	var out []mailmsg.SentEmail
	for _, id := range ids {
		m := f.data.Messages[id]
		messageID := id
		if v := m.SentHeaders["Message-Id"]; v != "" {
			messageID = v
		}
		for _, e := range m.Emails {
			out = append(out, mailmsg.SentEmail{ID: id, MessageID: messageID, From: e["from"], To: e["to"], Cc: e["cc"], NotSentTo: e["not_sent_to"], ReplyTo: e["reply_to"], Subject: e["subject"], Headers: e["headers"]})
		}
	}
	return out
}

func messageOrder(id string) int {
	dot := strings.IndexByte(id, '.')
	at := strings.IndexByte(id, '@')
	if dot < 0 || at < dot {
		return 0
	}
	n, _ := strconv.Atoi(id[dot+1 : at])
	return n
}
