package sms

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

var clock = time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)

const (
	account  = "AC00000000000000000000000000000001"
	messages = "/2010-04-01/Accounts/" + account + "/Messages.json"
	fetchOne = "/2010-04-01/Accounts/" + account + "/Messages/"
)

type rig struct {
	t     *testing.T
	f     *Fake
	rec   *record.Recorder
	gate  *record.Gate
	hooks *webhook.Queue
	file  string
	calls string
}

func newRig(t *testing.T, file string) *rig {
	t.Helper()
	dir := t.TempDir()
	if file == "" {
		file = filepath.Join(dir, "sms.json")
	}
	calls := filepath.Join(dir, "calls.jsonl")
	rec, err := record.Create(calls)
	if err != nil {
		t.Fatal(err)
	}
	act := record.NewActivity()
	gate := record.NewGate()
	hooks := webhook.New(act, gate)
	f, err := New(file, func() time.Time { return clock }, rec, act, hooks)
	if err != nil {
		t.Fatal(err)
	}
	return &rig{t: t, f: f, rec: rec, gate: gate, hooks: hooks, file: file, calls: calls}
}

func (g *rig) finish() []record.Call {
	g.t.Helper()
	g.hooks.Close()
	if err := g.f.Close(); err != nil {
		g.t.Fatal(err)
	}
	g.rec.Close()
	calls, err := record.Load(g.calls)
	if err != nil {
		g.t.Fatal(err)
	}
	return calls
}

func (g *rig) do(method, path, form string, auth bool) (int, map[string]any) {
	g.t.Helper()
	r := httptest.NewRequest(method, "http://fake"+path, strings.NewReader(form))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if auth {
		r.SetBasicAuth(account, "token")
	}
	w := httptest.NewRecorder()
	g.f.ServeHTTP(w, r)
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		g.t.Fatalf("%s %s: %v: %s", method, path, err, w.Body)
	}
	return w.Code, body
}

func TestSendAndFetch(t *testing.T) {
	g := newRig(t, "")
	status, m := g.do("POST", messages, "To=%2B12025550142&From=%2B15005550006&Body=Hello", true)
	if status != 201 || m["sid"] != "SM00000000000000000000000000000001" || m["status"] != "queued" ||
		m["date_created"] != "Mon, 05 Jan 2026 09:00:00 +0000" || m["to"] != "+12025550142" || m["from"] != "+15005550006" ||
		m["body"] != "Hello" || m["date_sent"] != nil || m["direction"] != "outbound-api" || m["api_version"] != "2010-04-01" ||
		m["account_sid"] != account || m["num_segments"] != "1" || m["num_media"] != "0" {
		t.Fatalf("created: %d %v", status, m)
	}
	status, m = g.do("POST", messages, "To=%2B12025550143&MessagingServiceSid=MG1&Body=Hi&MediaUrl=https://x/a.png&MediaUrl=https://x/b.png", true)
	if status != 201 || m["sid"] != "SM00000000000000000000000000000002" || m["from"] != nil || m["messaging_service_sid"] != "MG1" || m["num_media"] != "2" {
		t.Fatalf("second: %d %v", status, m)
	}
	status, m = g.do("GET", fetchOne+"SM00000000000000000000000000000001.json", "", true)
	if status != 200 || m["status"] != "delivered" || m["date_sent"] != "Mon, 05 Jan 2026 09:00:00 +0000" || m["body"] != "Hello" {
		t.Fatalf("fetched: %d %v", status, m)
	}
	status, m = g.do("GET", fetchOne+"SM00000000000000000000000000000009.json", "", true)
	if status != 404 || m["code"] != float64(20404) {
		t.Fatalf("unknown sid: %d %v", status, m)
	}

	status, _ = g.do("GET", "/2010-04-01/Accounts/AC00000000000000000000000000000002/Messages/SM00000000000000000000000000000001.json", "", true)
	if status != 404 {
		t.Fatalf("other account's message: %d", status)
	}
	calls := g.finish()
	if len(calls) != 5 || calls[0].Service != "sms" || calls[0].Kind != record.Request || calls[0].Status != 201 {
		t.Fatalf("recorded: %+v", calls)
	}
	req := calls[0].Request.(map[string]any)
	if req["To"] != "+12025550142" || req["Body"] != "Hello" {
		t.Fatalf("recorded request: %v", req)
	}
}

func TestStateCarriesCounters(t *testing.T) {
	g := newRig(t, "")
	g.do("POST", messages, "To=%2B12025550142&From=%2B15005550006&Body=a", true)
	g.finish()
	g2 := newRig(t, g.file)
	_, m := g2.do("POST", messages, "To=%2B12025550142&From=%2B15005550006&Body=b", true)
	if m["sid"] != "SM00000000000000000000000000000002" {
		t.Fatalf("a fork must continue the snapshot's counter: %v", m["sid"])
	}
	_, m = g2.do("GET", fetchOne+"SM00000000000000000000000000000001.json", "", true)
	if m["body"] != "a" {
		t.Fatalf("saved message: %v", m)
	}
	g2.finish()
}

func TestErrors(t *testing.T) {
	g := newRig(t, "")
	cases := []struct {
		name, form string
		code       int
	}{
		{"missing To", "From=%2B15005550006&Body=x", 21604},
		{"missing From", "To=%2B12025550142&Body=x", 21603},
		{"missing Body", "To=%2B12025550142&From=%2B15005550006", 21602},
		{"a messaging service replaces From", "To=%2B12025550142&MessagingServiceSid=MG1", 21602},
		{"malformed To", "To=12025550142&From=%2B15005550006&Body=x", 21211},
		{"malformed From", "To=%2B12025550142&From=not%20valid%21&Body=x", 21212},
		{"invalid To", "To=%2B15005550001&From=%2B15005550006&Body=x", 21211},
		{"unroutable To", "To=%2B15005550002&From=%2B15005550006&Body=x", 21612},
		{"no permission To", "To=%2B15005550003&From=%2B15005550006&Body=x", 21408},
		{"blocked To", "To=%2B15005550004&From=%2B15005550006&Body=x", 21610},
		{"not a mobile To", "To=%2B15005550009&From=%2B15005550006&Body=x", 21614},
		{"invalid From", "To=%2B12025550142&From=%2B15005550001&Body=x", 21212},
		{"not SMS-capable From", "To=%2B12025550142&From=%2B15005550007&Body=x", 21606},
		{"full queue From", "To=%2B12025550142&From=%2B15005550008&Body=x", 21611},
		{"bad callback", "To=%2B12025550142&From=%2B15005550006&Body=x&StatusCallback=nope", 21609},
	}
	for _, c := range cases {
		status, m := g.do("POST", messages, c.form, true)
		if status != 400 || m["status"] != float64(400) || m["code"] != float64(c.code) || m["message"] == "" ||
			m["more_info"] != fmt.Sprintf("https://www.twilio.com/docs/errors/%d", c.code) {
			t.Errorf("%s: %d %v", c.name, status, m)
		}
	}

	status, m := g.do("POST", messages, "To=%2B12025550142&From=%2B15005550006&Body=x", true)
	if status != 201 || m["sid"] != "SM00000000000000000000000000000001" {
		t.Fatalf("after failures: %d %v", status, m)
	}

	calls := g.finish()
	if len(calls) != len(cases)+1 || calls[0].Status != 400 {
		t.Fatalf("recorded %d calls", len(calls))
	}
}

func TestWithoutCredentialsIsAStray(t *testing.T) {
	g := newRig(t, "")
	status, m := g.do("POST", messages, "To=%2B12025550142&From=%2B15005550006&Body=x", false)
	if status != 401 || m["code"] != float64(20003) {
		t.Fatalf("no credentials: %d %v", status, m)
	}
	calls := g.finish()
	if len(calls) != 0 || g.rec.Strays() != 1 {
		t.Fatalf("a request without credentials is not the app's: %d calls, %d strays", len(calls), g.rec.Strays())
	}
}

func TestUnsupported(t *testing.T) {
	g := newRig(t, "")
	status, m := g.do("GET", messages, "", true)
	if status != 404 || m["code"] != float64(20404) {
		t.Fatalf("list isn't supported: %d %v", status, m)
	}
	g.finish()
}

func TestStatusCallbacks(t *testing.T) {
	type got struct {
		path, query, signature string
		form                   url.Values
	}
	var mu sync.Mutex
	var seen []got
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(b))
		mu.Lock()
		seen = append(seen, got{r.URL.Path, r.URL.RawQuery, r.Header.Get("X-Twilio-Signature"), form})
		mu.Unlock()
		w.WriteHeader(200)
	}))
	defer app.Close()
	g := newRig(t, "")
	g.f.SetApp(app.URL, nil)
	cb := "https://booking.example.test/webhooks/twilio?booking=b1"
	g.gate.Enter()
	status, m := g.do("POST", messages, "To=%2B12025550142&From=%2B15005550006&Body=x&StatusCallback="+url.QueryEscape(cb), true)
	if status != 201 || m["status"] != "queued" {
		g.gate.Leave()
		t.Fatalf("send: %d %v", status, m)
	}

	g.do("POST", messages, "To=%2B12025550143&From=%2B15005550006&Body=y", true)
	g.gate.Leave()
	calls := g.finish()
	if len(seen) != 2 {
		t.Fatalf("callbacks: %+v", seen)
	}
	for i, status := range []string{"sent", "delivered"} {
		c := seen[i]
		if c.path != "/webhooks/twilio" || c.query != "booking=b1" || c.form.Get("MessageStatus") != status || c.form.Get("SmsStatus") != status ||
			c.form.Get("MessageSid") != "SM00000000000000000000000000000001" || c.form.Get("To") != "+12025550142" || c.form.Get("From") != "+15005550006" ||
			c.form.Get("AccountSid") != account || c.form.Get("ApiVersion") != "2010-04-01" {
			t.Errorf("callback %d: %+v", i, c)
		}

		mac := hmac.New(sha1.New, []byte(AuthToken))
		mac.Write([]byte(cb))
		for _, k := range []string{"AccountSid", "ApiVersion", "From", "MessageSid", "MessageStatus", "SmsSid", "SmsStatus", "To"} {
			mac.Write([]byte(k + c.form.Get(k)))
		}
		if want := base64.StdEncoding.EncodeToString(mac.Sum(nil)); c.signature != want {
			t.Errorf("callback %d signature %q, want %q", i, c.signature, want)
		}
	}

	var kinds []string
	for _, c := range calls {
		kinds = append(kinds, c.Kind)
	}
	if strings.Join(kinds, " ") != "request request webhook webhook" || calls[2].Status != 200 {
		t.Fatalf("recorded kinds: %v", kinds)
	}
	if req := calls[2].Request.(map[string]any); req["MessageStatus"] != "sent" || calls[2].Path != "/webhooks/twilio" {
		t.Fatalf("recorded callback: %+v", calls[2])
	}
}

type slowWriter struct {
	http.ResponseWriter
	delay time.Duration
}

func (w slowWriter) WriteHeader(status int) {
	time.Sleep(w.delay)
	w.ResponseWriter.WriteHeader(status)
}

func TestStatusCallbackRecordedAfterRequest(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(200)
	}))
	defer app.Close()
	g := newRig(t, "")
	g.f.SetApp(app.URL, nil)
	cb := "https://booking.example.test/webhooks/twilio?booking=b1"
	r := httptest.NewRequest("POST", "http://fake"+messages, strings.NewReader("To=%2B12025550142&From=%2B15005550006&Body=x&StatusCallback="+url.QueryEscape(cb)))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.SetBasicAuth(account, "token")
	w := httptest.NewRecorder()
	g.f.ServeHTTP(slowWriter{w, 50 * time.Millisecond}, r)
	if w.Code != 201 {
		t.Fatalf("send: %d %s", w.Code, w.Body)
	}
	calls := g.finish()
	var kinds []string
	for _, c := range calls {
		kinds = append(kinds, c.Kind)
	}
	if strings.Join(kinds, " ") != "request webhook webhook" {
		t.Fatalf("recorded kinds: %v", kinds)
	}
}
