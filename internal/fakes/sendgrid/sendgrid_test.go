package sendgrid

import (
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailmsg"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

var clock = time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)

type rig struct {
	t     *testing.T
	f     *Fake
	rec   *record.Recorder
	file  string
	calls string
}

func newRig(t *testing.T, file string) *rig {
	t.Helper()
	dir := t.TempDir()
	if file == "" {
		file = filepath.Join(dir, "sendgrid.json")
	}
	calls := filepath.Join(dir, "calls.jsonl")
	rec, err := record.Create(calls)
	if err != nil {
		t.Fatal(err)
	}
	f, err := New(file, func() time.Time { return clock }, rec, record.NewActivity())
	if err != nil {
		t.Fatal(err)
	}
	g := &rig{t: t, f: f, rec: rec, file: file, calls: calls}
	t.Cleanup(func() { rec.Close() })
	return g
}

func (g *rig) finish() []record.Call {
	g.t.Helper()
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

func (g *rig) send(method, path string, body any, auth bool) (int, string, map[string]any) {
	g.t.Helper()
	b, _ := json.Marshal(body)
	if s, ok := body.(string); ok {
		b = []byte(s)
	}
	r := httptest.NewRequest(method, "http://fake"+path, strings.NewReader(string(b)))
	r.Header.Set("Content-Type", "application/json")
	if auth {
		r.Header.Set("Authorization", "Bearer SG.doppel")
	}
	w := httptest.NewRecorder()
	g.f.ServeHTTP(w, r)
	if got := w.Header().Get("Date"); got != clock.UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT") {
		g.t.Fatalf("HTTP Date: %q", got)
	}
	var out map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			g.t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	return w.Code, w.Header().Get("X-Message-Id"), out
}

func emails(t *testing.T, calls []record.Call) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, c := range calls {
		if section, items, ok := Kind.Entries(c); ok && section == "emails" {
			out = append(out, items...)
		}
	}
	return out
}

func same(t *testing.T, got, want any) {
	t.Helper()
	var g, w any
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(want)
	json.Unmarshal(gb, &g)
	json.Unmarshal(wb, &w)
	if !reflect.DeepEqual(g, w) {
		gb, _ = json.MarshalIndent(g, "", " ")
		wb, _ = json.MarshalIndent(w, "", " ")
		t.Fatalf("got\n%s\nwant\n%s", gb, wb)
	}
}

type obj = map[string]any
type list = []any

func TestSend(t *testing.T) {
	g := newRig(t, "")
	code, id, out := g.send("POST", "/v3/mail/send", obj{
		"personalizations": list{
			obj{"to": list{obj{"email": "ada@example.com", "name": "Ada Lovelace"}}, "cc": list{obj{"email": "carol@example.com"}},
				"bcc": list{obj{"email": "audit@example.com"}}, "substitutions": obj{"-name-": "Ada"}, "headers": obj{"X-Who": "-name-"},
				"custom_args": obj{"user": "1"}},
			obj{"to": list{obj{"email": "bob@example.com"}}, "subject": "Hey -name-", "substitutions": obj{"-name-": "Bob"}, "send_at": 1767614400},
		},
		"from":              obj{"email": "bookings@example.com", "name": "Booking"},
		"reply_to":          obj{"email": "support@example.com"},
		"subject":           "Hello -name-",
		"content":           list{obj{"type": "text/plain", "value": "Hi -name-"}, obj{"type": "text/html", "value": "<p>Hi -name-</p>"}},
		"attachments":       list{obj{"content": base64.StdEncoding.EncodeToString([]byte("%PDF-1.4 fake")), "type": "application/pdf", "filename": "receipt.pdf"}},
		"headers":           obj{"X-Booking": "42"},
		"categories":        list{"booking"},
		"custom_args":       obj{"app": "booking"},
		"tracking_settings": obj{"click_tracking": obj{"enable": false}},
	}, true)
	if code != 202 || id != "doppelmsg0000000000001" || out != nil {
		t.Fatalf("%d %q %v", code, id, out)
	}
	att := obj{"filename": "receipt.pdf", "content_type": "application/pdf", "size": 13, "sha256": mailmsg.Digest([]byte("%PDF-1.4 fake"))}
	opts := obj{"tracking_settings": obj{"click_tracking": obj{"enable": false}}}
	same(t, emails(t, g.finish()), []obj{
		{"from": "Booking <bookings@example.com>", "to": list{"Ada Lovelace <ada@example.com>"}, "cc": list{"carol@example.com"}, "bcc": list{"audit@example.com"},
			"reply_to": list{"support@example.com"}, "subject": "Hello Ada", "text": "Hi Ada", "html": "<p>Hi Ada</p>",
			"headers": obj{"X-Booking": "42", "X-Who": "Ada"}, "tags": list{"booking"}, "metadata": obj{"app": "booking", "user": "1"},
			"options": opts, "attachments": list{att}},
		{"from": "Booking <bookings@example.com>", "to": list{"bob@example.com"}, "reply_to": list{"support@example.com"},
			"subject": "Hey Bob", "text": "Hi Bob", "html": "<p>Hi Bob</p>", "headers": obj{"X-Booking": "42"}, "tags": list{"booking"},
			"metadata": obj{"app": "booking"}, "scheduled_at": "2026-01-05T12:00:00Z", "options": opts, "attachments": list{att}},
	})
}

func TestTemplateAndInline(t *testing.T) {
	g := newRig(t, "")
	code, _, out := g.send("POST", "/v3/mail/send", obj{
		"personalizations": list{obj{"to": list{obj{"email": "ada@example.com"}}, "dynamic_template_data": obj{"name": "Ada", "n": 3}}},
		"from":             obj{"email": "a@example.com"},
		"template_id":      "d-123",
		"reply_to_list":    list{obj{"email": "x@example.com"}, obj{"email": "y@example.com", "name": "Y"}},
		"attachments":      list{obj{"content": base64.StdEncoding.EncodeToString([]byte("PNG")), "type": "image/png", "filename": "logo.png", "disposition": "inline", "content_id": "logo"}},
	}, true)
	if code != 202 {
		t.Fatalf("%d %v", code, out)
	}
	same(t, emails(t, g.finish()), []obj{{
		"from": "a@example.com", "to": list{"ada@example.com"}, "subject": nil, "reply_to": list{"x@example.com", "Y <y@example.com>"},
		"template":    obj{"id": "d-123", "variables": obj{"name": "Ada", "n": 3}},
		"attachments": list{obj{"filename": "logo.png", "content_type": "image/png", "size": 3, "sha256": mailmsg.Digest([]byte("PNG")), "content_id": "logo", "inline": true}},
	}})
}

func TestSandbox(t *testing.T) {
	g := newRig(t, "")
	code, id, _ := g.send("POST", "/v3/mail/send", obj{
		"personalizations": list{obj{"to": list{obj{"email": "ada@example.com"}}}}, "from": obj{"email": "a@example.com"},
		"subject": "x", "content": list{obj{"type": "text/plain", "value": "x"}}, "mail_settings": obj{"sandbox_mode": obj{"enable": true}},
	}, true)
	if code != 200 || id != "" {
		t.Fatalf("%d %q", code, id)
	}
	calls := g.finish()
	if len(calls) != 1 || len(emails(t, calls)) != 0 {
		t.Fatalf("calls %+v", calls)
	}
}

func TestErrors(t *testing.T) {
	g := newRig(t, "")
	code, _, out := g.send("POST", "/v3/mail/send", obj{"personalizations": list{obj{"to": list{obj{"email": "nope"}}, "cc": list{obj{"email": "b@example.com"}}, "bcc": list{obj{"email": "b@example.com"}}}},
		"attachments": list{obj{"content": "%%%", "filename": "x"}}, "sections": obj{}}, true)
	if code != 400 {
		t.Fatalf("%d %v", code, out)
	}
	var fields []string
	for _, e := range out["errors"].([]any) {
		m := e.(map[string]any)
		fields = append(fields, m["field"].(string))
		if m["help"] == nil || m["message"] == "" {
			t.Fatalf("error %v", m)
		}
	}
	if got := strings.Join(fields, " "); got != "attachments.0.content sections from.email personalizations.0.to.0.email personalizations.0.bcc subject content" {
		t.Fatalf("fields: %s\n%v", got, out)
	}
	if code, _, out := g.send("POST", "/v3/mail/send", "{not json", true); code != 400 || out["errors"].([]any)[0].(map[string]any)["message"] != "Bad Request" {
		t.Fatalf("bad JSON: %d %v", code, out)
	}
	if code, _, out := g.send("GET", "/v3/templates", nil, true); code != 404 || !strings.Contains(out["errors"].([]any)[0].(map[string]any)["message"].(string), "does not support GET /v3/templates") {
		t.Fatalf("unknown route: %d %v", code, out)
	}
	if code, _, out := g.send("POST", "/v3/mail/send", obj{}, false); code != 401 || out["errors"].([]any)[0].(map[string]any)["message"] != "authorization required" {
		t.Fatalf("no auth: %d %v", code, out)
	}
	calls := g.finish()
	if len(calls) != 3 || len(emails(t, calls)) != 0 || g.rec.Strays() != 1 {
		t.Fatalf("calls %d strays %d", len(calls), g.rec.Strays())
	}
}

func TestStateContinues(t *testing.T) {
	body := obj{"personalizations": list{obj{"to": list{obj{"email": "ada@example.com"}}}}, "from": obj{"email": "a@example.com"},
		"subject": "x", "content": list{obj{"type": "text/plain", "value": "x"}}}
	g := newRig(t, "")
	g.send("POST", "/v3/mail/send", body, true)
	g.finish()
	h := newRig(t, g.file)
	if _, id, _ := h.send("POST", "/v3/mail/send", body, true); id != "doppelmsg0000000000002" {
		t.Fatalf("id %q", id)
	}
	h.finish()
}

func TestRejectsUnsupportedNestedFields(t *testing.T) {
	g := newRig(t, "")
	for field, extra := range map[string]obj{
		"attachments.0.mystery":             {"attachments": list{obj{"filename": "a.txt", "content": "eA==", "mystery": true}}},
		"content.0.mystery":                 {"content": list{obj{"type": "text/plain", "value": "x", "mystery": true}}},
		"mail_settings.sandbox_mode.enable": {"mail_settings": obj{"sandbox_mode": obj{"enable": "true"}}},
		"tracking_settings.mystery":         {"tracking_settings": obj{"mystery": obj{}}},
		"reply_to_list":                     {"reply_to_list": "reply@example.com"},
		"custom_args":                       {"custom_args": "ignored"},
	} {
		body := obj{"from": obj{"email": "a@example.com"}, "personalizations": list{obj{"to": list{obj{"email": "b@example.com"}}}}, "subject": "x", "content": list{obj{"type": "text/plain", "value": "x"}}}
		for k, v := range extra {
			body[k] = v
		}
		code, _, out := g.send("POST", sendPath, body, true)
		b, _ := json.Marshal(out)
		if code != 400 || !strings.Contains(string(b), field) {
			t.Errorf("%s: %d %s", field, code, b)
		}
	}
	if code, _, _ := g.send("POST", sendPath, `{} {}`, true); code != 400 {
		t.Fatalf("trailing JSON: %d", code)
	}
	if got := emails(t, g.finish()); len(got) != 0 {
		t.Fatalf("invalid sends became emails: %v", got)
	}
}
