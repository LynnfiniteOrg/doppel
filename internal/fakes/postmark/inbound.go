package postmark

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailmsg"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const InboundPassword = "doppel-fake-postmark-inbound-password"

const mtasv = "mtasv.net"

type inboundAddress struct {
	Email       string `json:"Email"`
	Name        string `json:"Name"`
	MailboxHash string `json:"MailboxHash"`
}

type inboundHeader struct {
	Name  string `json:"Name"`
	Value string `json:"Value"`
}

type inboundAttachment struct {
	Name          string `json:"Name"`
	Content       string `json:"Content"`
	ContentType   string `json:"ContentType"`
	ContentLength int    `json:"ContentLength"`
	ContentID     string `json:"ContentID"`
}

type inboundMessage struct {
	FromName          string              `json:"FromName"`
	MessageStream     string              `json:"MessageStream"`
	From              string              `json:"From"`
	FromFull          inboundAddress      `json:"FromFull"`
	To                string              `json:"To"`
	ToFull            []inboundAddress    `json:"ToFull"`
	Cc                string              `json:"Cc"`
	CcFull            []inboundAddress    `json:"CcFull"`
	Bcc               string              `json:"Bcc"`
	BccFull           []inboundAddress    `json:"BccFull"`
	OriginalRecipient string              `json:"OriginalRecipient"`
	Subject           string              `json:"Subject"`
	MessageID         string              `json:"MessageID"`
	ReplyTo           string              `json:"ReplyTo"`
	MailboxHash       string              `json:"MailboxHash"`
	Date              string              `json:"Date"`
	TextBody          string              `json:"TextBody"`
	HtmlBody          string              `json:"HtmlBody"`
	StrippedTextReply string              `json:"StrippedTextReply"`
	Tag               string              `json:"Tag"`
	Headers           []inboundHeader     `json:"Headers"`
	Attachments       []inboundAttachment `json:"Attachments"`
}

var ownHeaders = map[string]bool{"From": true, "To": true, "Cc": true, "Reply-To": true, "Subject": true, "Date": true,
	"Content-Type": true, "Content-Transfer-Encoding": true}

func MailboxHash(address string) string {
	local, _, _ := strings.Cut(address, "@")
	_, hash, _ := strings.Cut(local, "+")
	return hash
}

func full(list []string) []inboundAddress {
	out := []inboundAddress{}
	for _, a := range mailmsg.ParseList(list) {
		out = append(out, inboundAddress{a.Email, a.Name, MailboxHash(a.Email)})
	}
	return out
}

func (f *Fake) SetInbound(hooks *webhook.Queue, c *Config, dir string) {
	f.hooks, f.inbound, f.dir = hooks, *c, dir
}

func (f *Fake) SetApp(url string, transport http.RoundTripper) { f.app.Set(url, transport) }

func (f *Fake) control(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case mailmsg.InboundPath:
		f.deliverInbound(w, r)
	case mailmsg.SentPath:
		mailmsg.WriteSent(w, r, f.sent())
	default:
		mailmsg.ControlError(w, 404, fmt.Sprintf("doppel's fake Postmark has no %s (%s, %s)", r.URL.Path, mailmsg.InboundPath, mailmsg.SentPath))
	}
}

func (f *Fake) deliverInbound(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		mailmsg.ControlError(w, 405, "POST "+mailmsg.InboundPath+" delivers an email to the app")
		return
	}
	body, err := mailmsg.ReadControl(r, batchLimit)
	if err != nil {
		mailmsg.ControlError(w, 413, err.Error())
		return
	}
	in, err := mailmsg.DecodeInbound(body, "Postmark", f.dir, "tag")
	if err != nil {
		mailmsg.ControlError(w, 400, err.Error())
		return
	}
	where := in.Path
	if where == "" {
		where = f.inbound.InboundPath
	}
	if where == "" {
		mailmsg.ControlError(w, 400, `give the "path" on the app to deliver to, or set fakes.postmark.inbound_path`)
		return
	}
	target, user, err := f.app.Target(where)
	if err != nil {
		mailmsg.ControlError(w, 400, err.Error())
		return
	}
	if in.BadSignature && user == nil && f.inbound.InboundUser == "" {
		mailmsg.ControlError(w, 400, "Postmark signs nothing: with no basic auth (fakes.postmark.inbound_user, or credentials in the path's URL) there is nothing for bad_signature to get wrong")
		return
	}

	f.mu.Lock()
	f.data.InboundCounter++
	n := f.data.InboundCounter
	f.mu.Unlock()
	sender := in.EnvelopeSender()
	built := in.Build(f.clock(), fmt.Sprintf("<doppel-inbound-%d@%s>", n, mailmsg.Domain(sender)))
	recipient := in.EnvelopeRecipient()

	from := mailmsg.ParseList([]string{in.From})[0]
	m := inboundMessage{
		FromName: from.Name, MessageStream: "inbound", From: from.Email, FromFull: inboundAddress{from.Email, from.Name, MailboxHash(from.Email)},
		To: strings.Join(in.To, ", "), ToFull: full(in.To), Cc: strings.Join(in.Cc, ", "), CcFull: full(in.Cc),
		BccFull: []inboundAddress{}, OriginalRecipient: recipient, Subject: in.Subject,
		MessageID: fmt.Sprintf("00000000-0000-4000-9000-%012d", n), ReplyTo: strings.Join(in.ReplyTo, ", "),
		MailboxHash: MailboxHash(recipient), Date: built.Date, TextBody: in.Text, HtmlBody: in.HTML, Tag: in.Tag,
		Headers: []inboundHeader{}, Attachments: []inboundAttachment{},
	}
	switch {
	case in.StrippedText != nil:
		m.StrippedTextReply = *in.StrippedText
	case built.Header("In-Reply-To") != "" || built.Header("References") != "":
		m.StrippedTextReply = in.Text
	}
	for _, h := range built.Headers {
		if !ownHeaders[canonical(h.Name)] {
			m.Headers = append(m.Headers, inboundHeader{h.Name, h.Value})
		}
	}
	for _, a := range in.Attachments {
		m.Attachments = append(m.Attachments, inboundAttachment{a.Filename, base64.StdEncoding.EncodeToString(a.Data), a.ContentType, len(a.Data), cid(a.ContentID)})
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.Encode(m)
	payload := bytes.TrimSpace(buf.Bytes())

	header := http.Header{"Content-Type": {"application/json"}}
	switch {
	case user != nil:
		p, _ := user.Password()
		if in.BadSignature {
			p = "not-the-password"
		}
		header.Set("Authorization", basicAuth(user.Username(), p))
	case f.inbound.InboundUser != "":
		p := InboundPassword
		if in.BadSignature {
			p = "not-the-password"
		}
		header.Set("Authorization", basicAuth(f.inbound.InboundUser, p))
	}
	recorded := record.Body("application/json", payload)
	if rm, ok := recorded.(map[string]any); ok {
		for i, a := range rm["Attachments"].([]any) {
			am := a.(map[string]any)
			delete(am, "Content")
			am["Size"] = len(in.Attachments[i].Data)
			am["Sha256"] = mailmsg.Digest(in.Attachments[i].Data)
		}
	}
	res := f.app.Deliver(f.hooks, f.rec, mailmsg.Delivery{Service: service, Target: target, Header: header, Body: payload, Recorded: recorded})
	mailmsg.Delivered(w, res, map[string]any{"message_id": built.MessageID, "MessageID": m.MessageID})
}

func cid(id string) string {
	if id == "" {
		return ""
	}
	return "cid:" + id
}

func canonical(name string) string {
	parts := strings.Split(strings.ToLower(name), "-")
	for i, p := range parts {
		if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, "-")
}

func basicAuth(user, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
}

func (f *Fake) sent() []mailmsg.SentEmail {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := make([]string, 0, len(f.data.Emails))
	for id := range f.data.Emails {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var out []mailmsg.SentEmail
	for _, id := range ids {
		e := f.data.Emails[id]
		messageID, _ := e["SentMessageID"].(string)
		if messageID == "" {
			messageID = "<" + id + "@" + mtasv + ">"
		}
		submitted, _ := e["SubmittedAt"].(string)
		out = append(out, mailmsg.SentEmail{ID: id, MessageID: messageID, From: e["from"], To: e["to"], Cc: e["cc"],
			ReplyTo: e["reply_to"], Subject: e["subject"], Headers: e["headers"], CreatedAt: submitted})
	}
	return out
}

func sentMessageID(m map[string]any) string {
	list, _ := m["Headers"].([]any)
	for _, h := range list {
		hm, _ := h.(map[string]any)
		if name, _ := hm["Name"].(string); strings.EqualFold(name, "Message-ID") {
			v, _ := hm["Value"].(string)
			return v
		}
	}
	return ""
}
