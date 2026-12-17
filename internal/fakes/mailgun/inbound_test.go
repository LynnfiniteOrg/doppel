package mailgun

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type received struct {
	path   string
	header http.Header
	body   []byte
}

func inboundApp(t *testing.T, g *rig, status int, dir string) (*[]received, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var got []received
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, received{r.URL.RequestURI(), r.Header.Clone(), b})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	q := webhook.New(record.NewActivity(), record.NewGate())
	t.Cleanup(q.Close)
	g.f.SetInbound(q, "/inbound/mailgun", dir)
	g.f.SetApp(srv.URL, nil)
	return &got, &mu
}

func (g *rig) inbound(body string) (int, map[string]any) {
	g.t.Helper()
	code, out := g.do("POST", "/_doppel/inbound", "application/json", []byte(body), false)
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		g.t.Fatalf("inbound: %d %s", code, out)
	}
	return code, m
}

func verify(key, timestamp, token, signature string) bool {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(timestamp))
	mac.Write([]byte(token))
	return hmac.Equal([]byte(hex.EncodeToString(mac.Sum(nil))), []byte(signature))
}

const reply = `{
	"from": "Ada Lovelace <ada@example.com>",
	"to": "Support <reply+T0k3N.Case@support.example.com>",
	"subject": "Re: Your booking",
	"text": "Yes, Tuesday works.\n\n> On Monday you wrote:\n> Does Tuesday work?",
	"stripped_text": "Yes, Tuesday works.",
	"in_reply_to": "<welcome-1@mg.example.com>",
	"headers": {"X-Mailer": "doppel-test"}
}`

func TestInboundForward(t *testing.T) {
	g := newRig(t, "")
	got, _ := inboundApp(t, g, 200, "")
	code, out := g.inbound(reply)
	if code != 200 || out["delivered"] != true || out["status"] != float64(200) || out["path"] != "/inbound/mailgun" {
		t.Fatalf("control answer %d %v", code, out)
	}
	if len(*got) != 1 {
		t.Fatalf("app got %d posts", len(*got))
	}
	r := (*got)[0]
	if ct := r.header.Get("Content-Type"); ct != "application/x-www-form-urlencoded" {
		t.Fatalf("content type %q", ct)
	}
	form, err := url.ParseQuery(string(r.body))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"recipient": "reply+T0k3N.Case@support.example.com", "sender": "ada@example.com",
		"from": "Ada Lovelace <ada@example.com>", "subject": "Re: Your booking",
		"body-plain":    "Yes, Tuesday works.\n\n> On Monday you wrote:\n> Does Tuesday work?",
		"stripped-text": "Yes, Tuesday works.", "stripped-signature": "",
		"Message-Id": "<doppel-inbound-1@example.com>", "In-Reply-To": "<welcome-1@mg.example.com>",
		"References": "<welcome-1@mg.example.com>", "X-Mailer": "doppel-test",
		"To": "Support <reply+T0k3N.Case@support.example.com>", "Date": "Mon, 5 Jan 2026 09:00:00 +0000",
		"timestamp": "1767603600", "token": "doppel00000000000000000000000000000000000000000001",
	}
	for k, v := range want {
		if form.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, form.Get(k), v)
		}
	}
	if len(form.Get("token")) != 50 {
		t.Errorf("token %q is not 50 characters", form.Get("token"))
	}
	for _, k := range []string{"body-html", "stripped-html", "attachment-count", "attachment-1"} {
		if form.Has(k) {
			t.Errorf("%s is set for a plain-text email without attachments", k)
		}
	}
	if !verify(WebhookSigningKey, form.Get("timestamp"), form.Get("token"), form.Get("signature")) {
		t.Fatalf("Mailgun's check refuses the signature %q", form.Get("signature"))
	}
	var headers [][2]string
	if err := json.Unmarshal([]byte(form.Get("message-headers")), &headers); err != nil {
		t.Fatalf("message-headers %q: %v", form.Get("message-headers"), err)
	}
	if !strings.Contains(form.Get("message-headers"), `["From","Ada Lovelace <ada@example.com>"]`) {
		t.Fatalf("message-headers %s", form.Get("message-headers"))
	}
	if headers[0] != [2]string{"From", "Ada Lovelace <ada@example.com>"} {
		t.Fatalf("message-headers start %v", headers[0])
	}
	calls := g.finish()
	var hooks []record.Call
	for _, c := range calls {
		if c.Kind == record.Webhook {
			hooks = append(hooks, c)
		}
	}
	if len(hooks) != 1 || hooks[0].Service != "mailgun" || hooks[0].Path != "/inbound/mailgun" || hooks[0].Status != 200 {
		t.Fatalf("recorded %+v", calls)
	}
	req := hooks[0].Request.(map[string]any)
	if req["recipient"] != "reply+T0k3N.Case@support.example.com" || req["signature"] != form.Get("signature") {
		t.Fatalf("recorded request %v", req)
	}
	if len(calls) != 1 {
		t.Fatalf("the control call must not be recorded besides its delivery: %+v", calls)
	}
}

func TestInboundForwardAttachments(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "fixtures"), 0o755)
	os.WriteFile(filepath.Join(dir, "fixtures", "invoice.pdf"), []byte("%PDF-1.4 doppel"), 0o644)
	g := newRig(t, "")
	got, _ := inboundApp(t, g, 200, dir)
	code, out := g.inbound(`{"from": "ada@example.com", "to": "support@example.com", "subject": "Files",
		"text": "See attached.", "html": "<p>See <img src=\"cid:logo1\"></p>",
		"attachments": [
			{"filename": "notes.txt", "content_type": "text/plain", "content": "hello"},
			{"filename": "logo.png", "content_type": "image/png", "content_base64": "iVBORw0K", "content_id": "logo1", "inline": true},
			{"file": "fixtures/invoice.pdf", "content_type": "application/pdf"}
		]}`)
	if code != 200 || out["delivered"] != true {
		t.Fatalf("control answer %d %v", code, out)
	}
	r := (*got)[0]
	media, params, _ := mime.ParseMediaType(r.header.Get("Content-Type"))
	if media != "multipart/form-data" {
		t.Fatalf("content type %q", media)
	}
	mf, err := multipart.NewReader(bytes.NewReader(r.body), params["boundary"]).ReadForm(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	if mf.Value["attachment-count"][0] != "3" || mf.Value["body-html"][0] != `<p>See <img src="cid:logo1"></p>` || mf.Value["stripped-html"][0] != mf.Value["body-html"][0] {
		t.Fatalf("fields %v", mf.Value)
	}
	var cids map[string]string
	json.Unmarshal([]byte(mf.Value["content-id-map"][0]), &cids)
	if cids["<logo1>"] != "attachment-2" || len(cids) != 1 {
		t.Fatalf("content-id-map %v", cids)
	}
	for i, want := range []struct{ name, ctype, data string }{{"notes.txt", "text/plain", "hello"}, {"logo.png", "image/png", "\x89PNG\r\n"}, {"invoice.pdf", "application/pdf", "%PDF-1.4 doppel"}} {
		fh := mf.File["attachment-"+string(rune('1'+i))][0]
		file, _ := fh.Open()
		b, _ := io.ReadAll(file)
		if fh.Filename != want.name || fh.Header.Get("Content-Type") != want.ctype || string(b) != want.data {
			t.Fatalf("attachment-%d: %s %s %q", i+1, fh.Filename, fh.Header.Get("Content-Type"), b)
		}
	}
	if !verify(WebhookSigningKey, mf.Value["timestamp"][0], mf.Value["token"][0], mf.Value["signature"][0]) {
		t.Fatal("bad signature")
	}
	calls := g.finish()
	att := calls[0].Request.(map[string]any)["attachment-3"].(map[string]any)
	if att["filename"] != "invoice.pdf" || att["size"] != json.Number("15") && att["size"] != float64(15) {
		t.Fatalf("recorded attachment %v", att)
	}
}

func TestInboundMIME(t *testing.T) {
	g := newRig(t, "")
	got, _ := inboundApp(t, g, 204, "")
	code, out := g.inbound(`{"path": "http://app.example.com:3000/rails/action_mailbox/mailgun/inbound_emails/mime", "from": "ada@example.com",
		"to": ["support@example.com"], "cc": "Bob <bob@example.com>", "subject": "Ré: booking", "text": "Ça marche.",
		"in_reply_to": "<a@x>", "references": ["<root@x>", "<a@x>"],
		"attachments": [{"filename": "a.txt", "content": "A"}]}`)
	if code != 200 || out["status"] != float64(204) || out["path"] != "/rails/action_mailbox/mailgun/inbound_emails/mime" {
		t.Fatalf("control answer %d %v", code, out)
	}
	r := (*got)[0]
	form, _ := url.ParseQuery(string(r.body))
	if r.header.Get("Content-Type") != "application/x-www-form-urlencoded" || form.Has("body-plain") || form.Has("attachment-1") {
		t.Fatalf("a mime post: %s %v", r.header.Get("Content-Type"), form)
	}
	if !verify(WebhookSigningKey, form.Get("timestamp"), form.Get("token"), form.Get("signature")) {
		t.Fatal("bad signature")
	}
	msg, err := mail.ReadMessage(strings.NewReader(form.Get("body-mime")))
	if err != nil {
		t.Fatal(err)
	}
	dec := new(mime.WordDecoder)
	subject, _ := dec.DecodeHeader(msg.Header.Get("Subject"))
	if subject != "Ré: booking" || msg.Header.Get("In-Reply-To") != "<a@x>" || msg.Header.Get("References") != "<root@x> <a@x>" || msg.Header.Get("Cc") != "Bob <bob@example.com>" {
		t.Fatalf("message headers %v", msg.Header)
	}
	media, params, _ := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if media != "multipart/mixed" {
		t.Fatalf("content type %s", media)
	}
	mr := multipart.NewReader(msg.Body, params["boundary"])
	text, _ := mr.NextPart()
	b, _ := io.ReadAll(text)
	if string(b) != "Ça marche." {
		t.Fatalf("text part %q", b)
	}
	att, _ := mr.NextPart()
	if att.FileName() != "a.txt" {
		t.Fatalf("attachment %q", att.FileName())
	}
}

func TestInboundBadSignature(t *testing.T) {
	g := newRig(t, "")
	got, _ := inboundApp(t, g, 406, "")
	code, out := g.inbound(`{"from": "eve@example.com", "to": "support@example.com", "subject": "x", "text": "x", "bad_signature": true}`)
	if code != 200 || out["status"] != float64(406) {
		t.Fatalf("control answer %d %v", code, out)
	}
	form, _ := url.ParseQuery(string((*got)[0].body))
	if verify(WebhookSigningKey, form.Get("timestamp"), form.Get("token"), form.Get("signature")) {
		t.Fatal("a bad signature verified")
	}
	if calls := g.finish(); calls[0].Status != 406 {
		t.Fatalf("recorded %+v", calls[0])
	}
}

func TestInboundStore(t *testing.T) {
	g := newRig(t, "")
	got, _ := inboundApp(t, g, 200, "")
	code, out := g.inbound(`{"action": "store", "from": "ada@example.com", "to": "support@mg.example.com", "subject": "Stored",
		"text": "body", "attachments": [{"filename": "a.txt", "content_type": "text/plain", "content": "AAA"}]}`)
	if code != 200 || out["storage_key"] != "doppelstored000000000001" {
		t.Fatalf("control answer %d %v", code, out)
	}
	r := (*got)[0]
	_, params, _ := mime.ParseMediaType(r.header.Get("Content-Type"))
	mf, err := multipart.NewReader(bytes.NewReader(r.body), params["boundary"]).ReadForm(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	messageURL := mf.Value["message-url"][0]
	if messageURL != "http://fake/v3/domains/mg.example.com/messages/doppelstored000000000001" || mf.Value["domain"][0] != "mg.example.com" || len(mf.File) != 0 {
		t.Fatalf("notify fields %v files %v", mf.Value, mf.File)
	}
	var atts []map[string]any
	json.Unmarshal([]byte(mf.Value["attachments"][0]), &atts)
	if len(atts) != 1 || atts[0]["name"] != "a.txt" || atts[0]["size"] != float64(3) || atts[0]["url"] != messageURL+"/attachments/0" {
		t.Fatalf("attachments %v", atts)
	}
	path := strings.TrimPrefix(messageURL, "http://fake")
	if code, _ := g.do("GET", path, "", nil, false); code != 401 {
		t.Fatalf("a stored message needs the API key: %d", code)
	}
	code, body := g.do("GET", path, "", nil, true)
	var msg map[string]any
	json.Unmarshal([]byte(body), &msg)
	if code != 200 || msg["body-plain"] != "body" || msg["recipients"] != "support@mg.example.com" {
		t.Fatalf("stored message %d %s", code, body)
	}
	r2 := httptest.NewRequest("GET", "http://fake"+path, nil)
	r2.SetBasicAuth("api", "key")
	r2.Header.Set("Accept", "message/rfc2822")
	w := httptest.NewRecorder()
	g.f.ServeHTTP(w, r2)
	json.Unmarshal(w.Body.Bytes(), &msg)
	if !strings.Contains(msg["body-mime"].(string), "Subject: Stored\r\n") {
		t.Fatalf("body-mime %v", msg)
	}
	if code, body := g.do("GET", path+"/attachments/0", "", nil, true); code != 200 || body != "AAA" {
		t.Fatalf("attachment %d %q", code, body)
	}
	if code, _ := g.do("GET", "/v3/domains/mg.example.com/messages/nope", "", nil, true); code != 404 {
		t.Fatalf("unknown stored message: %d", code)
	}
	g.finish()
	g2 := newRig(t, g.file)
	if code, _ := g2.do("GET", path, "", nil, true); code != 200 {
		t.Fatalf("stored message after a reload: %d", code)
	}
	inboundApp(t, g2, 200, "")
	if _, out := g2.inbound(`{"from": "a@example.com", "to": "b@example.com", "text": "x"}`); out["message_id"] != "<doppel-inbound-2@example.com>" {
		t.Fatalf("the inbound counter must continue from the state: %v", out)
	}
}

func TestInboundRefused(t *testing.T) {
	g := newRig(t, "")
	inboundApp(t, g, 200, "")
	g.f.inboundPath = ""
	for body, want := range map[string]string{
		`{"from": "a@example.com", "to": "b@example.com", "text": "x"}`:                                      `give the "path"`,
		`{"path": "/in/json", "from": "a@example.com", "to": "b@example.com", "text": "x"}`:                  "JSON",
		`{"path": "/in", "from": "a@example.com", "to": "b@example.com", "html": "<p>x</p>"}`:                "give the text",
		`{"path": "/in", "from": "a@example.com", "to": "b@example.com", "text": "x", "tag": "t"}`:           `"tag"`,
		`{"path": "/in", "from": "a@example.com", "to": "b@example.com", "action": "drop"}`:                  `"drop"`,
		`{"path": "/in", "from": "nobody", "to": "b@example.com"}`:                                           "from",
		`{"path": "/in", "from": "a@example.com", "to": "b@example.com", "headers": {"Date": "x"}}`:          `"date"`,
		`{"path": "/in", "from": "a@example.com", "to": "b@example.com", "attachments": [{"file": "../x"}]}`: "relative path",
	} {
		code, out := g.inbound(body)
		if code != 400 || !strings.Contains(out["error"].(string), want) {
			t.Errorf("%s: %d %v, want an error with %s", body, code, out, want)
		}
	}
	if calls := g.finish(); len(calls) != 0 {
		t.Fatalf("refused control calls deliver nothing: %+v", calls)
	}
}

func TestInboundDeliveryFailed(t *testing.T) {
	g := newRig(t, "")
	q := webhook.New(record.NewActivity(), record.NewGate())
	defer q.Close()
	g.f.SetInbound(q, "/in", "")
	g.f.SetApp("http://127.0.0.1:1", nil)
	code, out := g.inbound(`{"from": "a@example.com", "to": "b@example.com", "text": "x"}`)
	if code != 502 || out["delivered"] != false || !strings.Contains(out["error"].(string), "delivery failed") {
		t.Fatalf("%d %v", code, out)
	}
}

func TestInboundDeterministic(t *testing.T) {
	var bodies []string
	for i := 0; i < 2; i++ {
		g := newRig(t, "")
		got, _ := inboundApp(t, g, 200, "")
		g.inbound(`{"from": "a@example.com", "to": "b@example.com", "text": "x", "html": "<b>x</b>", "attachments": [{"filename": "a", "content": "1"}]}`)
		bodies = append(bodies, string((*got)[0].header.Get("Content-Type"))+string((*got)[0].body))
	}
	if bodies[0] != bodies[1] {
		t.Fatal("two forks got different posts")
	}
}

func TestSentLookup(t *testing.T) {
	g := newRig(t, "")
	g.form("/v3/mg.example.com/messages", url.Values{"from": {"a@mg.example.com"}, "to": {"Ada <ada@example.com>"}, "subject": {"One"}, "text": {"x"}})
	g.form("/v3/mg.example.com/messages", url.Values{"from": {"a@mg.example.com"}, "to": {"bob@example.com"}, "subject": {"Two"}, "text": {"x"}, "h:Message-Id": {"<own-2@mg.example.com>"}})
	code, body := g.do("GET", "/_doppel/sent", "", nil, false)
	var out struct {
		Emails []map[string]any `json:"emails"`
	}
	json.Unmarshal([]byte(body), &out)
	if code != 200 || len(out.Emails) != 2 {
		t.Fatalf("%d %s", code, body)
	}
	if out.Emails[0]["message_id"] != "<20260105090000.000001@mg.example.com>" || out.Emails[0]["subject"] != "One" {
		t.Fatalf("first %v", out.Emails[0])
	}
	if out.Emails[1]["message_id"] != "<own-2@mg.example.com>" {
		t.Fatalf("second %v", out.Emails[1])
	}
	_, body = g.do("GET", "/_doppel/sent?to=ADA@example.com", "", nil, false)
	json.Unmarshal([]byte(body), &out)
	if len(out.Emails) != 1 || out.Emails[0]["subject"] != "One" {
		t.Fatalf("filtered %s", body)
	}
}
