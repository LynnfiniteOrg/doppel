package sendgrid

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

var inClock = time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)

type post struct {
	header http.Header
	body   []byte
}

type inRig struct {
	t     *testing.T
	f     *Fake
	rec   *record.Recorder
	calls string
	got   []post
}

func newInRig(t *testing.T, c Config, status int) *inRig {
	t.Helper()
	dir := t.TempDir()
	g := &inRig{t: t, calls: filepath.Join(dir, "calls.jsonl")}
	rec, err := record.Create(g.calls)
	if err != nil {
		t.Fatal(err)
	}
	g.rec = rec
	t.Cleanup(func() { rec.Close() })
	f, err := New(filepath.Join(dir, "sendgrid.json"), func() time.Time { return inClock }, rec, record.NewActivity())
	if err != nil {
		t.Fatal(err)
	}
	g.f = f
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		g.got = append(g.got, post{r.Header.Clone(), b})
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	q := webhook.New(record.NewActivity(), record.NewGate())
	t.Cleanup(q.Close)
	f.SetInbound(q, &c, "")
	f.SetApp(srv.URL, nil)
	return g
}

func (g *inRig) inbound(body string) (int, map[string]any) {
	g.t.Helper()
	r := httptest.NewRequest("POST", "http://fake/_doppel/inbound", strings.NewReader(body))
	w := httptest.NewRecorder()
	g.f.ServeHTTP(w, r)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		g.t.Fatalf("%d %s", w.Code, w.Body)
	}
	return w.Code, out
}

func (g *inRig) form() (*multipart.Form, post) {
	g.t.Helper()
	p := g.got[len(g.got)-1]
	media, params, _ := mime.ParseMediaType(p.header.Get("Content-Type"))
	if media != "multipart/form-data" {
		g.t.Fatalf("content type %q", media)
	}
	mf, err := multipart.NewReader(bytes.NewReader(p.body), params["boundary"]).ReadForm(1 << 20)
	if err != nil {
		g.t.Fatal(err)
	}
	return mf, p
}

func verify(t *testing.T, p post) bool {
	t.Helper()
	der, _ := base64.StdEncoding.DecodeString(PublicKey)
	key, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		t.Fatal(err)
	}
	sig, _ := base64.StdEncoding.DecodeString(p.header.Get("X-Twilio-Email-Event-Webhook-Signature"))
	sum := sha256.Sum256(append([]byte(p.header.Get("X-Twilio-Email-Event-Webhook-Timestamp")), p.body...))
	return ecdsa.VerifyASN1(key.(*ecdsa.PublicKey), sum[:], sig)
}

func one(mf *multipart.Form, k string) string {
	if v := mf.Value[k]; len(v) == 1 {
		return v[0]
	}
	return "<missing>"
}

func TestInboundParsed(t *testing.T) {
	g := newInRig(t, Config{InboundPath: "/inbound/sendgrid"}, 200)
	code, out := g.inbound(`{"from": "Ada <ada@example.com>", "to": "Desk <reply+AbC9@in.example.com>", "cc": "bob@example.com",
		"subject": "Re: Ticket", "text": "Yes.", "html": "<p>Yes.</p>", "in_reply_to": "<t1@desk.example.com>",
		"attachments": [{"filename": "a.txt", "content_type": "text/plain", "content": "AAA"}, {"filename": "i.png", "content_type": "image/png", "content_base64": "AAEC", "content_id": "img1", "inline": true}]}`)
	if code != 200 || out["status"] != float64(200) || out["path"] != "/inbound/sendgrid" {
		t.Fatalf("%d %v", code, out)
	}
	mf, p := g.form()
	want := map[string]string{
		"to": "Desk <reply+AbC9@in.example.com>", "cc": "bob@example.com", "from": "Ada <ada@example.com>", "subject": "Re: Ticket",
		"text": "Yes.", "html": "<p>Yes.</p>", "sender_ip": "192.0.2.1", "SPF": "pass", "dkim": "{@example.com : pass}",
		"envelope":        `{"to":["reply+AbC9@in.example.com"],"from":"ada@example.com"}`,
		"attachments":     "2",
		"charsets":        `{"to":"UTF-8","cc":"UTF-8","from":"UTF-8","subject":"UTF-8","text":"UTF-8","html":"UTF-8"}`,
		"attachment-info": `{"attachment1":{"filename":"a.txt","name":"a.txt","type":"text/plain"},"attachment2":{"filename":"i.png","name":"i.png","type":"image/png","content-id":"img1"}}`,
		"content-ids":     `{"img1":"attachment2"}`,
	}
	for k, v := range want {
		if got := one(mf, k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	for _, k := range []string{"spam_score", "spam_report", "email"} {
		if _, ok := mf.Value[k]; ok {
			t.Errorf("%s is posted", k)
		}
	}
	headers := one(mf, "headers")
	if !strings.Contains(headers, "In-Reply-To: <t1@desk.example.com>\n") || !strings.Contains(headers, "Message-ID: <doppel-inbound-1@example.com>\n") {
		t.Fatalf("headers %q", headers)
	}
	fh := mf.File["attachment2"][0]
	file, _ := fh.Open()
	b, _ := io.ReadAll(file)
	if fh.Filename != "i.png" || fh.Header.Get("Content-Type") != "image/png" || !bytes.Equal(b, []byte{0, 1, 2}) {
		t.Fatalf("attachment2 %s %q", fh.Filename, b)
	}
	if p.header.Get("Authorization") != "" {
		t.Fatal("auth without inbound_user")
	}
	if p.header.Get("X-Twilio-Email-Event-Webhook-Timestamp") != "1767603600" || !verify(t, p) {
		t.Fatalf("SendGrid's check refuses the signature: %v", p.header)
	}
	g.rec.Close()
	calls, _ := record.Load(g.calls)
	if len(calls) != 1 || calls[0].Kind != record.Webhook || calls[0].Request.(map[string]any)["to"] != "Desk <reply+AbC9@in.example.com>" {
		t.Fatalf("recorded %+v", calls)
	}
	if att := calls[0].Request.(map[string]any)["attachment1"].(map[string]any); att["sha256"] == nil || att["filename"] != "a.txt" {
		t.Fatalf("recorded attachment %v", att)
	}
}

func TestInboundRaw(t *testing.T) {
	g := newInRig(t, Config{InboundPath: "/rails/action_mailbox/sendgrid/inbound_emails", InboundRaw: true, InboundUser: "actionmailbox"}, 204)
	code, out := g.inbound(`{"from": "ada@example.com", "to": "desk@example.com", "subject": "Hi", "text": "Hello",
		"spam_score": "0.1", "spam_report": "Spam detection software ...", "attachments": [{"filename": "a.txt", "content": "AAA"}]}`)
	if code != 200 || out["status"] != float64(204) {
		t.Fatalf("%d %v", code, out)
	}
	mf, p := g.form()
	var keys []string
	for k := range mf.Value {
		keys = append(keys, k)
	}
	if len(keys) != 11 || len(mf.File) != 0 {
		t.Fatalf("raw fields %v, files %v", keys, mf.File)
	}
	if one(mf, "spam_score") != "0.1" || one(mf, "charsets") != `{"to":"UTF-8","from":"UTF-8","subject":"UTF-8"}` {
		t.Fatalf("fields %v", mf.Value)
	}
	msg, err := mail.ReadMessage(strings.NewReader(one(mf, "email")))
	if err != nil || msg.Header.Get("Subject") != "Hi" || !strings.HasPrefix(msg.Header.Get("Content-Type"), "multipart/mixed") {
		t.Fatalf("email %v %v", err, msg)
	}
	user, pass, ok := (&http.Request{Header: p.header}).BasicAuth()
	if !ok || user != "actionmailbox" || pass != InboundPassword || !verify(t, p) {
		t.Fatalf("auth %q %q %v", user, pass, ok)
	}
}

func TestInboundBadSignature(t *testing.T) {
	g := newInRig(t, Config{InboundUser: "desk"}, 403)
	_, out := g.inbound(`{"path": "/in", "from": "eve@example.com", "to": "desk@example.com", "text": "x", "bad_signature": true}`)
	_, p := g.form()
	if out["status"] != float64(403) || verify(t, p) {
		t.Fatalf("a bad signature verified: %v", out)
	}
	if _, pass, _ := (&http.Request{Header: p.header}).BasicAuth(); pass == InboundPassword {
		t.Fatal("a bad delivery carries the right password")
	}
	g.inbound(`{"path": "https://parse:s3cret@desk.example.com:8443/in?k=1", "from": "a@example.com", "to": "desk@example.com", "text": "x"}`)
	_, p = g.form()
	if user, pass, _ := (&http.Request{Header: p.header}).BasicAuth(); user != "parse" || pass != "s3cret" {
		t.Fatalf("URL credentials %q %q", user, pass)
	}
}

func TestInboundDeterministic(t *testing.T) {
	var seen []string
	for i := 0; i < 2; i++ {
		g := newInRig(t, Config{InboundPath: "/in"}, 200)
		g.inbound(`{"from": "a@example.com", "to": "b@example.com", "text": "x", "attachments": [{"filename": "a", "content": "1"}]}`)
		p := g.got[0]
		seen = append(seen, p.header.Get("Content-Type")+p.header.Get("X-Twilio-Email-Event-Webhook-Signature")+string(p.body))
	}
	if seen[0] != seen[1] {
		t.Fatal("two forks got different posts")
	}
}

func TestInboundRefused(t *testing.T) {
	g := newInRig(t, Config{}, 200)
	for body, want := range map[string]string{
		`{"from": "a@example.com", "to": "b@example.com"}`:                                      `"path"`,
		`{"path": "/in", "from": "a@example.com", "to": "b@example.com", "action": "store"}`:    `"action"`,
		`{"path": "/in", "from": "a@example.com", "to": "b@example.com", "spam_score": "high"}`: "not a number",
		`{"path": "/in", "from": "a@example.com", "to": "b@example.com", "spam_report": "x"}`:   "spam_score",
	} {
		if code, out := g.inbound(body); code != 400 || !strings.Contains(out["error"].(string), want) {
			t.Errorf("%s: %d %v, want %s", body, code, out, want)
		}
	}
	if err := (&Config{InboundUser: "a:b"}).Check(nil); err == nil {
		t.Fatal("a user with a colon")
	}
	if err := (&Config{InboundPath: "inbound"}).Check(nil); err == nil {
		t.Fatal("a path without a slash")
	}
}

func TestSentLookup(t *testing.T) {
	g := newInRig(t, Config{}, 200)
	send := `{"personalizations": [{"to": [{"email": "ada@example.com"}], "headers": {"Message-ID": "<t1@desk.example.com>"}}, {"to": [{"email": "bob@example.com"}]}],
		"from": {"email": "desk@example.com"}, "reply_to": {"email": "reply+T1@in.example.com"}, "subject": "Ticket", "content": [{"type": "text/plain", "value": "x"}]}`
	r := httptest.NewRequest("POST", "http://fake/v3/mail/send", strings.NewReader(send))
	r.Header.Set("Authorization", "Bearer SG.x")
	w := httptest.NewRecorder()
	g.f.ServeHTTP(w, r)
	if w.Code != 202 {
		t.Fatalf("send %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	g.f.ServeHTTP(w, httptest.NewRequest("GET", "http://fake/_doppel/sent", nil))
	var out struct {
		Emails []map[string]any `json:"emails"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Emails) != 2 || out.Emails[0]["message_id"] != "<t1@desk.example.com>" || out.Emails[1]["message_id"] != nil {
		t.Fatalf("%s", w.Body)
	}
	if rt := out.Emails[0]["reply_to"].([]any); rt[0] != "reply+T1@in.example.com" {
		t.Fatalf("reply_to %v", rt)
	}
}
