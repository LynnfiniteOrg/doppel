package postmark

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
	f, err := New(filepath.Join(dir, "postmark.json"), func() time.Time { return inClock }, rec, record.NewActivity())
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
	w := httptest.NewRecorder()
	g.f.ServeHTTP(w, httptest.NewRequest("POST", "http://fake/_doppel/inbound", strings.NewReader(body)))
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		g.t.Fatalf("%d %s", w.Code, w.Body)
	}
	return w.Code, out
}

func TestInbound(t *testing.T) {
	g := newInRig(t, Config{InboundPath: "/inbound/postmark", InboundUser: "postmark"}, 200)
	code, out := g.inbound(`{"from": "Ada Lovelace <ada@example.com>", "to": "\"Desk\" <desk+Tk1Zq@inbound.example.com>",
		"cc": "Bob <bob@example.com>", "reply_to": "ada.home@example.com", "subject": "Re: Ticket", "text": "Yes.\n\n> quoted",
		"html": "<p>Yes.</p>", "in_reply_to": "<t1@desk.example.com>", "tag": "support",
		"attachments": [{"filename": "a.txt", "content_type": "text/plain", "content": "AAA"}, {"filename": "i.png", "content_type": "image/png", "content_base64": "AAEC", "content_id": "img1", "inline": true}]}`)
	if code != 200 || out["status"] != float64(200) || out["MessageID"] != "00000000-0000-4000-9000-000000000001" {
		t.Fatalf("%d %v", code, out)
	}
	p := g.got[0]
	if p.header.Get("Content-Type") != "application/json" {
		t.Fatalf("content type %q", p.header.Get("Content-Type"))
	}
	if user, pass, ok := (&http.Request{Header: p.header}).BasicAuth(); !ok || user != "postmark" || pass != InboundPassword {
		t.Fatalf("auth %q %q", user, pass)
	}
	var keys []string
	dec := json.NewDecoder(strings.NewReader(string(p.body)))
	dec.Token()
	for dec.More() {
		k, _ := dec.Token()
		keys = append(keys, k.(string))
		var skip json.RawMessage
		dec.Decode(&skip)
	}
	want := "FromName MessageStream From FromFull To ToFull Cc CcFull Bcc BccFull OriginalRecipient Subject MessageID ReplyTo MailboxHash Date TextBody HtmlBody StrippedTextReply Tag Headers Attachments"
	if strings.Join(keys, " ") != want {
		t.Fatalf("keys %v", keys)
	}
	var m map[string]any
	json.Unmarshal(p.body, &m)
	for k, v := range map[string]any{
		"FromName": "Ada Lovelace", "From": "ada@example.com", "MessageStream": "inbound", "To": `"Desk" <desk+Tk1Zq@inbound.example.com>`,
		"Cc": "Bob <bob@example.com>", "Bcc": "", "OriginalRecipient": "desk+Tk1Zq@inbound.example.com", "MailboxHash": "Tk1Zq",
		"ReplyTo": "ada.home@example.com", "Date": "Mon, 5 Jan 2026 09:00:00 +0000", "TextBody": "Yes.\n\n> quoted",
		"StrippedTextReply": "Yes.\n\n> quoted", "Tag": "support",
	} {
		if m[k] != v {
			t.Errorf("%s = %#v, want %#v", k, m[k], v)
		}
	}
	to := m["ToFull"].([]any)[0].(map[string]any)
	if to["Email"] != "desk+Tk1Zq@inbound.example.com" || to["Name"] != "Desk" || to["MailboxHash"] != "Tk1Zq" {
		t.Fatalf("ToFull %v", to)
	}
	if bcc := m["BccFull"].([]any); len(bcc) != 0 {
		t.Fatalf("BccFull %v", bcc)
	}
	headers := map[string]string{}
	for _, h := range m["Headers"].([]any) {
		hm := h.(map[string]any)
		headers[hm["Name"].(string)] = hm["Value"].(string)
	}
	if headers["Message-ID"] != "<doppel-inbound-1@example.com>" || headers["In-Reply-To"] != "<t1@desk.example.com>" || headers["MIME-Version"] != "1.0" || headers["Subject"] != "" || headers["From"] != "" {
		t.Fatalf("Headers %v", headers)
	}
	att := m["Attachments"].([]any)[1].(map[string]any)
	content, _ := base64.StdEncoding.DecodeString(att["Content"].(string))
	if att["Name"] != "i.png" || att["ContentType"] != "image/png" || att["ContentLength"] != float64(3) || att["ContentID"] != "cid:img1" || string(content) != "\x00\x01\x02" {
		t.Fatalf("attachment %v", att)
	}
	if m["Attachments"].([]any)[0].(map[string]any)["ContentID"] != "" {
		t.Fatal("ContentID of a plain attachment")
	}
	g.rec.Close()
	calls, _ := record.Load(g.calls)
	req := calls[0].Request.(map[string]any)
	ra := req["Attachments"].([]any)[0].(map[string]any)
	if len(calls) != 1 || calls[0].Kind != record.Webhook || req["OriginalRecipient"] != "desk+Tk1Zq@inbound.example.com" || ra["Content"] != nil || ra["Sha256"] == nil {
		t.Fatalf("recorded %+v", calls)
	}
}

func TestStrippedTextReply(t *testing.T) {
	g := newInRig(t, Config{InboundPath: "/in"}, 200)
	for body, want := range map[string]string{
		`{"from": "a@example.com", "to": "b@example.com", "text": "Hi"}`:                                                     "",
		`{"from": "a@example.com", "to": "b@example.com", "text": "Hi", "references": "<x@y>"}`:                              "Hi",
		`{"from": "a@example.com", "to": "b@example.com", "text": "Hi\n> q", "stripped_text": "Hi", "in_reply_to": "<x@y>"}`: "Hi",
	} {
		g.inbound(body)
		var m map[string]any
		json.Unmarshal(g.got[len(g.got)-1].body, &m)
		if m["StrippedTextReply"] != want || m["MailboxHash"] != "" {
			t.Errorf("%s: StrippedTextReply %q, want %q", body, m["StrippedTextReply"], want)
		}
	}
}

func TestInboundAuth(t *testing.T) {
	g := newInRig(t, Config{InboundPath: "/in"}, 401)
	if code, out := g.inbound(`{"from": "a@example.com", "to": "b@example.com", "bad_signature": true}`); code != 400 || !strings.Contains(out["error"].(string), "signs nothing") {
		t.Fatalf("%d %v", code, out)
	}
	if _, out := g.inbound(`{"path": "https://hook:pw@app.example.com/in", "from": "a@example.com", "to": "b@example.com", "bad_signature": true}`); out["status"] != float64(401) {
		t.Fatalf("%v", out)
	}
	if user, pass, _ := (&http.Request{Header: g.got[0].header}).BasicAuth(); user != "hook" || pass == "pw" {
		t.Fatalf("bad auth sent %q %q", user, pass)
	}
	g.inbound(`{"path": "https://hook:pw@app.example.com/in", "from": "a@example.com", "to": "b@example.com"}`)
	if user, pass, _ := (&http.Request{Header: g.got[1].header}).BasicAuth(); user != "hook" || pass != "pw" {
		t.Fatalf("URL credentials %q %q", user, pass)
	}
	if code, out := g.inbound(`{"path": "/in", "from": "a@example.com", "to": "b@example.com", "spam_score": "1"}`); code != 400 || !strings.Contains(out["error"].(string), "spam_score") {
		t.Fatalf("%d %v", code, out)
	}
}

func TestSentLookup(t *testing.T) {
	g := newInRig(t, Config{}, 200)
	for _, body := range []string{
		`{"From": "desk@example.com", "To": "ada@example.com", "Subject": "One", "TextBody": "x", "ReplyTo": "reply+T1@in.example.com"}`,
		`{"From": "desk@example.com", "To": "bob@example.com", "Subject": "Two", "TextBody": "x", "Headers": [{"Name": "Message-ID", "Value": "<own@desk.example.com>"}]}`,
	} {
		r := httptest.NewRequest("POST", "http://fake/email", strings.NewReader(body))
		r.Header.Set("X-Postmark-Server-Token", "server-token")
		w := httptest.NewRecorder()
		g.f.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("send %d %s", w.Code, w.Body)
		}
	}
	w := httptest.NewRecorder()
	g.f.ServeHTTP(w, httptest.NewRequest("GET", "http://fake/_doppel/sent", nil))
	var out struct {
		Emails []map[string]any `json:"emails"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Emails) != 2 || out.Emails[0]["message_id"] != "<00000000-0000-4000-8000-000000000001@mtasv.net>" || out.Emails[1]["message_id"] != "<own@desk.example.com>" {
		t.Fatalf("%s", w.Body)
	}
	if out.Emails[0]["reply_to"].([]any)[0] != "reply+T1@in.example.com" {
		t.Fatalf("%v", out.Emails[0])
	}
}
