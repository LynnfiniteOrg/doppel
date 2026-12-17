package sendgrid

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"math/big"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailmsg"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
)

const InboundPassword = "doppel-fake-sendgrid-inbound-password"

const senderIP = "192.0.2.1"

var signingKey, otherKey = fixedKey("doppel fake sendgrid inbound parse"), fixedKey("doppel fake sendgrid, not the key")

var PublicKey = func() string {
	der, err := x509.MarshalPKIXPublicKey(&signingKey.PublicKey)
	if err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(der)
}()

func fixedKey(phrase string) *ecdsa.PrivateKey {
	sum := sha256.Sum256([]byte(phrase))
	n := elliptic.P256().Params().N
	d := new(big.Int).SetBytes(sum[:])
	d.Mod(d, new(big.Int).Sub(n, big.NewInt(1)))
	d.Add(d, big.NewInt(1))
	b := make([]byte, 32)
	d.FillBytes(b)
	k, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), b)
	if err != nil {
		panic(err)
	}
	return k
}

func Sign(key *ecdsa.PrivateKey, timestamp string, body []byte) string {
	h := sha256.New()
	h.Write([]byte(timestamp))
	h.Write(body)
	sig, err := key.Sign(nil, h.Sum(nil), crypto.SHA256)
	if err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(sig)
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
		mailmsg.ControlError(w, 404, fmt.Sprintf("doppel's fake SendGrid has no %s (%s, %s)", r.URL.Path, mailmsg.InboundPath, mailmsg.SentPath))
	}
}

func (f *Fake) deliverInbound(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		mailmsg.ControlError(w, 405, "POST "+mailmsg.InboundPath+" delivers an email to the app")
		return
	}
	body, err := mailmsg.ReadControl(r, BodyLimit)
	if err != nil {
		mailmsg.ControlError(w, 413, err.Error())
		return
	}
	in, err := mailmsg.DecodeInbound(body, "SendGrid", f.dir, "spam_score", "spam_report")
	if err != nil {
		mailmsg.ControlError(w, 400, err.Error())
		return
	}
	where := in.Path
	if where == "" {
		where = f.inbound.InboundPath
	}
	if where == "" {
		mailmsg.ControlError(w, 400, `give the "path" on the app to deliver to, or set fakes.sendgrid.inbound_path`)
		return
	}
	if in.SpamReport != "" && in.SpamScore == "" {
		mailmsg.ControlError(w, 400, "spam_report needs a spam_score: SendGrid posts both when it checks for spam")
		return
	}
	if in.SpamScore != "" {
		if _, err := strconv.ParseFloat(in.SpamScore, 64); err != nil {
			mailmsg.ControlError(w, 400, fmt.Sprintf("spam_score %q is not a number", in.SpamScore))
			return
		}
	}
	target, user, err := f.app.Target(where)
	if err != nil {
		mailmsg.ControlError(w, 400, err.Error())
		return
	}

	f.mu.Lock()
	f.data.InboundCounter++
	n := f.data.InboundCounter
	f.mu.Unlock()
	recipient, sender := in.EnvelopeRecipient(), in.EnvelopeSender()
	built := in.Build(f.clock(), fmt.Sprintf("<doppel-inbound-%d@%s>", n, mailmsg.Domain(sender)))

	envelope := `{"to":` + mailmsg.JSON([]string{recipient}) + `,"from":` + mailmsg.JSON(sender) + `}`
	to, cc := strings.Join(in.To, ", "), strings.Join(in.Cc, ", ")
	dkim := "{@" + mailmsg.Domain(sender) + " : pass}"
	spam := func(fields [][2]string) [][2]string {
		if in.SpamScore == "" {
			return fields
		}
		return append(fields, [2]string{"spam_report", in.SpamReport}, [2]string{"spam_score", in.SpamScore})
	}
	var fields [][2]string
	var files []mailmsg.FormFile
	if f.inbound.InboundRaw {
		fields = [][2]string{{"dkim", dkim}, {"email", string(built.Raw)}, {"to", to}, {"from", in.From}, {"sender_ip", senderIP}}
		fields = spam(fields)
		fields = append(fields, [2]string{"envelope", envelope}, [2]string{"subject", in.Subject},
			[2]string{"charsets", charsets(in, false)}, [2]string{"SPF", "pass"})
	} else {
		fields = [][2]string{{"headers", built.HeaderBlock()}, {"dkim", dkim}}
		ids, info := attachmentInfo(in)
		if ids != "" {
			fields = append(fields, [2]string{"content-ids", ids})
		}
		fields = append(fields, [2]string{"to", to})
		if cc != "" {
			fields = append(fields, [2]string{"cc", cc})
		}
		if in.Text != "" {
			fields = append(fields, [2]string{"text", in.Text})
		}
		if in.HTML != "" {
			fields = append(fields, [2]string{"html", in.HTML})
		}
		fields = append(fields, [2]string{"from", in.From}, [2]string{"sender_ip", senderIP})
		fields = spam(fields)
		fields = append(fields, [2]string{"envelope", envelope}, [2]string{"attachments", strconv.Itoa(len(in.Attachments))},
			[2]string{"subject", in.Subject})
		if info != "" {
			fields = append(fields, [2]string{"attachment-info", info})
		}
		fields = append(fields, [2]string{"charsets", charsets(in, true)}, [2]string{"SPF", "pass"})
		for i, a := range in.Attachments {
			files = append(files, mailmsg.FormFile{Field: "attachment" + strconv.Itoa(i+1), Filename: a.Filename, ContentType: a.ContentType, Data: a.Data})
		}
	}
	payload, ctype := mailmsg.Form(built.MessageID, fields, files)
	timestamp := strconv.FormatInt(f.clock().Unix(), 10)
	key := signingKey
	password := InboundPassword
	if in.BadSignature {
		key, password = otherKey, "not-the-password"
	}
	header := http.Header{"Content-Type": {ctype}}
	header.Set("X-Twilio-Email-Event-Webhook-Signature", Sign(key, timestamp, payload))
	header.Set("X-Twilio-Email-Event-Webhook-Timestamp", timestamp)
	switch {
	case user != nil:
		p, _ := user.Password()
		if in.BadSignature {
			p = "not-the-password"
		}
		header.Set("Authorization", basicAuth(user.Username(), p))
	case f.inbound.InboundUser != "":
		header.Set("Authorization", basicAuth(f.inbound.InboundUser, password))
	}
	recorded := mailmsg.RecordForm(fields, files)
	if raw, ok := recorded["email"].(string); ok {
		email, _ := mailmsg.Parse([]byte(raw), []string{recipient})
		recorded["email"] = email
	}
	res := f.app.Deliver(f.hooks, f.rec, mailmsg.Delivery{Service: service, Target: target, Header: header, Body: payload, Recorded: recorded})
	mailmsg.Delivered(w, res, map[string]any{"message_id": built.MessageID})
}

func basicAuth(user, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
}

func charsets(in *mailmsg.Inbound, parsed bool) string {
	keys := []string{"to"}
	if parsed && len(in.Cc) > 0 {
		keys = append(keys, "cc")
	}
	keys = append(keys, "from", "subject")
	if parsed && in.Text != "" {
		keys = append(keys, "text")
	}
	if parsed && in.HTML != "" {
		keys = append(keys, "html")
	}
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = strconv.Quote(k) + `:"UTF-8"`
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func attachmentInfo(in *mailmsg.Inbound) (ids, info string) {
	if len(in.Attachments) == 0 {
		return "", ""
	}
	var idParts, infoParts []string
	for i, a := range in.Attachments {
		field := "attachment" + strconv.Itoa(i+1)
		entry := map[string]string{"filename": a.Filename, "name": a.Filename, "type": a.ContentType}
		order := []string{"filename", "name", "type"}
		if a.ContentID != "" {
			entry["content-id"] = a.ContentID
			order = append(order, "content-id")
			idParts = append(idParts, mailmsg.JSON(a.ContentID)+":"+strconv.Quote(field))
		}
		var kv []string
		for _, k := range order {
			kv = append(kv, strconv.Quote(k)+":"+mailmsg.JSON(entry[k]))
		}
		infoParts = append(infoParts, strconv.Quote(field)+":{"+strings.Join(kv, ",")+"}")
	}
	info = "{" + strings.Join(infoParts, ",") + "}"
	if len(idParts) > 0 {
		ids = "{" + strings.Join(idParts, ",") + "}"
	}
	return ids, info
}

func (f *Fake) sent() []mailmsg.SentEmail {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := make([]string, 0, len(f.data.Messages))
	for id := range f.data.Messages {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var out []mailmsg.SentEmail
	for _, id := range ids {
		m := f.data.Messages[id]
		for i, e := range m.Emails {
			var messageID any
			if i < len(m.MessageIDs) && m.MessageIDs[i] != "" {
				messageID = m.MessageIDs[i]
			}
			out = append(out, mailmsg.SentEmail{ID: id, MessageID: messageID, From: e["from"], To: e["to"], Cc: e["cc"],
				ReplyTo: e["reply_to"], Subject: e["subject"], Headers: e["headers"], CreatedAt: m.CreatedAt})
		}
	}
	return out
}

func messageIDs(body map[string]any) []string {
	ps, _ := body["personalizations"].([]any)
	var out []string
	found := false
	for _, p := range ps {
		pm, ok := p.(map[string]any)
		if !ok {
			continue
		}
		id := headerValue(pm["headers"], "Message-ID")
		if id == "" {
			id = headerValue(body["headers"], "Message-ID")
		}
		found = found || id != ""
		out = append(out, id)
	}
	if !found {
		return nil
	}
	return out
}

func headerValue(headers any, name string) string {
	m, _ := headers.(map[string]any)
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.EqualFold(k, name) {
			s, _ := m[k].(string)
			return s
		}
	}
	return ""
}
