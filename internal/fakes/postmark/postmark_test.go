package postmark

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

type obj = map[string]any
type list = []any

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
		file = filepath.Join(dir, "postmark.json")
	}
	calls := filepath.Join(dir, "calls.jsonl")
	rec, err := record.Create(calls)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rec.Close() })
	f, err := New(file, func() time.Time { return clock }, rec, record.NewActivity())
	if err != nil {
		t.Fatal(err)
	}
	return &rig{t: t, f: f, rec: rec, file: file, calls: calls}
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

func (g *rig) post(path string, body any, token string) (int, string, any) {
	g.t.Helper()
	b, _ := json.Marshal(body)
	if s, ok := body.(string); ok {
		b = []byte(s)
	}
	r := httptest.NewRequest("POST", "http://fake"+path, strings.NewReader(string(b)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json")
	if token != "" {
		r.Header.Set("X-Postmark-Server-Token", token)
	}
	w := httptest.NewRecorder()
	g.f.ServeHTTP(w, r)
	if got := w.Header().Get("Date"); got != clock.UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT") {
		g.t.Fatalf("HTTP Date: %q", got)
	}
	var out any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		g.t.Fatalf("%d %s", w.Code, w.Body)
	}
	return w.Code, w.Header().Get("X-PM-ApiErrorCode"), out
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

const token = "server-token"

func TestSend(t *testing.T) {
	g := newRig(t, "")
	code, _, out := g.post("/email", obj{
		"From": "Booking <bookings@example.com>", "To": "Ada Lovelace <ada@example.com>, bob@example.com", "Cc": "carol@example.com",
		"Bcc": "audit@example.com", "ReplyTo": "support@example.com", "Subject": "Booking confirmed", "TextBody": "See you",
		"HtmlBody": "<p>See you</p>", "Tag": "booking", "Headers": list{obj{"Name": "X-Booking", "Value": "42"}},
		"Metadata": obj{"booking": "42"}, "TrackOpens": true, "TrackLinks": "HtmlOnly", "MessageStream": "outbound",
		"Attachments": list{obj{"Name": "receipt.pdf", "Content": base64.StdEncoding.EncodeToString([]byte("%PDF-1.4 fake")), "ContentType": "application/pdf"},
			obj{"Name": "logo.png", "Content": base64.StdEncoding.EncodeToString([]byte("PNG")), "ContentType": "image/png", "ContentID": "cid:logo.png"}},
	}, token)
	same(t, []any{code, out}, []any{200, obj{"To": "Ada Lovelace <ada@example.com>, bob@example.com", "SubmittedAt": "2026-01-05T09:00:00.0000000Z",
		"MessageID": "00000000-0000-4000-8000-000000000001", "ErrorCode": 0, "Message": "OK"}})
	same(t, emails(t, g.finish()), []obj{{
		"from": "Booking <bookings@example.com>", "to": list{"Ada Lovelace <ada@example.com>", "bob@example.com"}, "cc": list{"carol@example.com"},
		"bcc": list{"audit@example.com"}, "reply_to": list{"support@example.com"}, "subject": "Booking confirmed", "text": "See you",
		"html": "<p>See you</p>", "tags": list{"booking"}, "headers": obj{"X-Booking": "42"}, "metadata": obj{"booking": "42"},
		"options": obj{"TrackOpens": true, "TrackLinks": "HtmlOnly", "MessageStream": "outbound"},
		"attachments": list{
			obj{"filename": "receipt.pdf", "content_type": "application/pdf", "size": 13, "sha256": mailmsg.Digest([]byte("%PDF-1.4 fake"))},
			obj{"filename": "logo.png", "content_type": "image/png", "size": 3, "sha256": mailmsg.Digest([]byte("PNG")), "content_id": "logo.png", "inline": true},
		},
	}})
}

func TestBatch(t *testing.T) {
	g := newRig(t, "")
	code, _, out := g.post("/email/batch", list{
		obj{"From": "a@example.com", "To": "ada@example.com", "Subject": "1", "TextBody": "x"},
		obj{"From": "a@example.com", "To": "", "Subject": "2", "TextBody": "x"},
		obj{"From": "a@example.com", "To": "bob@example.com", "Subject": "3", "TextBody": "x"},
	}, token)
	same(t, []any{code, out}, []any{200, list{
		obj{"To": "ada@example.com", "SubmittedAt": "2026-01-05T09:00:00.0000000Z", "MessageID": "00000000-0000-4000-8000-000000000001", "ErrorCode": 0, "Message": "OK"},
		obj{"ErrorCode": 300, "Message": "Zero recipients specified"},
		obj{"To": "bob@example.com", "SubmittedAt": "2026-01-05T09:00:00.0000000Z", "MessageID": "00000000-0000-4000-8000-000000000002", "ErrorCode": 0, "Message": "OK"},
	}})
	got := emails(t, g.finish())
	if len(got) != 2 || got[0]["subject"] != "1" || got[1]["subject"] != "3" {
		t.Fatalf("emails %v", got)
	}
}

func TestTemplates(t *testing.T) {
	g := newRig(t, "")
	if code, _, out := g.post("/email/withTemplate", obj{"From": "a@example.com", "To": "ada@example.com", "TemplateAlias": "welcome", "TemplateModel": obj{"name": "Ada"}, "InlineCss": true}, token); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	code, _, out := g.post("/email/batchWithTemplates", obj{"Messages": list{
		obj{"From": "a@example.com", "To": "bob@example.com", "TemplateId": 7, "TemplateModel": obj{"name": "Bob"}},
		obj{"From": "a@example.com", "To": "eve@example.com", "TemplateModel": obj{}},
	}}, token)
	if code != 200 || out.([]any)[1].(map[string]any)["ErrorCode"] != float64(1101) {
		t.Fatalf("%d %v", code, out)
	}
	same(t, emails(t, g.finish()), []obj{
		{"from": "a@example.com", "to": list{"ada@example.com"}, "subject": nil, "options": obj{"InlineCss": true},
			"template": obj{"alias": "welcome", "variables": obj{"name": "Ada"}}},
		{"from": "a@example.com", "to": list{"bob@example.com"}, "subject": nil, "template": obj{"id": 7, "variables": obj{"name": "Bob"}}},
	})
}

func TestErrors(t *testing.T) {
	g := newRig(t, "")
	for _, c := range []struct {
		path string
		body any
		code int
		msg  string
	}{
		{"/email", obj{"To": "a@example.com", "TextBody": "x"}, 300, "Invalid 'From' address: ''."},
		{"/email", obj{"From": "a@example.com", "TextBody": "x"}, 300, "Zero recipients specified"},
		{"/email", obj{"From": "a@example.com", "To": "nope", "TextBody": "x"}, 300, "Invalid 'To' address: 'nope'."},
		{"/email", obj{"From": "a@example.com", "To": "b@example.com"}, 300, "Provide either email TextBody or HtmlBody or both."},
		{"/email", obj{"From": "a@example.com", "To": "b@example.com", "TextBody": "x", "Bogus": 1, "Other": 2}, 403, "Invalid request field(s): 'Bogus', 'Other'."},
		{"/email", "{not json", 402, "Received invalid JSON input."},
		{"/email/withTemplate", obj{"From": "a@example.com", "To": "b@example.com", "TemplateModel": obj{}}, 1101, "The request specifies neither TemplateId nor TemplateAlias."},
		{"/email/withTemplate", obj{"From": "a@example.com", "To": "b@example.com", "TemplateId": 1, "Subject": "x", "TemplateModel": obj{}}, 403, "Invalid request field(s): 'Subject'."},
		{"/email/batch", make(list, 501), 410, "You may only send up to 500 messages in a single batched request."},
	} {
		code, header, out := g.post(c.path, c.body, token)
		m, _ := out.(map[string]any)
		if code != 422 || m["ErrorCode"] != float64(c.code) || m["Message"] != c.msg || header != itoa(c.code) {
			t.Errorf("%s %v: %d %s %v", c.path, c.body, code, header, out)
		}
	}
	if code, _, out := g.post("/bounces", obj{}, token); code != 404 || !strings.Contains(out.(map[string]any)["Message"].(string), "does not support POST /bounces") {
		t.Errorf("unknown route: %d %v", code, out)
	}
	if code, _, out := g.post("/email", obj{}, ""); code != 401 || out.(map[string]any)["ErrorCode"] != float64(10) {
		t.Errorf("no token: %d %v", code, out)
	}
	code, _, out := g.post("/email", obj{"From": "a@example.com", "To": "b@example.com", "TextBody": "x"}, testToken)
	if code != 200 || out.(map[string]any)["MessageID"] != testMessageID {
		t.Errorf("test token: %d %v", code, out)
	}
	calls := g.finish()
	if len(calls) != 11 || len(emails(t, calls)) != 0 || g.rec.Strays() != 1 {
		t.Fatalf("calls %d emails %d strays %d", len(calls), len(emails(t, calls)), g.rec.Strays())
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestStateContinues(t *testing.T) {
	body := obj{"From": "a@example.com", "To": "b@example.com", "TextBody": "x"}
	g := newRig(t, "")
	g.post("/email", body, token)
	g.finish()
	h := newRig(t, g.file)
	if _, _, out := h.post("/email", body, token); out.(map[string]any)["MessageID"] != "00000000-0000-4000-8000-000000000002" {
		t.Fatalf("%v", out)
	}
	h.finish()
}

func TestRejectsUnsupportedNestedFields(t *testing.T) {
	g := newRig(t, "")
	for _, extra := range []obj{
		{"Headers": list{obj{"Name": "X-Test", "Value": "x", "Ignored": true}}},
		{"Headers": list{obj{"Name": "X-Test", "Value": 7}}},
		{"Attachments": list{obj{"Name": "a.txt", "Content": "eA==", "Ignored": true}}},
		{"Metadata": obj{"number": 7}}, {"TrackOpens": "true"},
	} {
		body := obj{"From": "a@example.com", "To": "b@example.com", "TextBody": "x"}
		for k, v := range extra {
			body[k] = v
		}
		if code, _, out := g.post("/email", body, token); code != 422 {
			t.Errorf("%v: %d %v", extra, code, out)
		}
	}
	if code, _, _ := g.post("/email", `{} {}`, token); code != 422 {
		t.Fatalf("trailing JSON: %d", code)
	}
	if got := emails(t, g.finish()); len(got) != 0 {
		t.Fatalf("invalid sends became emails: %v", got)
	}
}

func TestSDKAttachmentShape(t *testing.T) {
	g := newRig(t, "")
	code, _, out := g.post("/email", obj{"From": "a@example.com", "To": "b@example.com", "TextBody": "x", "Attachments": list{
		obj{"Name": "r.pdf", "Content": base64.StdEncoding.EncodeToString([]byte("%PDF")), "ContentType": "application/pdf", "ContentID": nil},
		obj{"Name": "logo.png", "Content": base64.StdEncoding.EncodeToString([]byte("PNG")), "ContentType": "image/png", "ContentLength": 3, "Disposition": "inline"},
	}}, token)
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	got := emails(t, g.finish())
	atts := got[0]["attachments"].([]any)
	if len(atts) != 2 || atts[0].(map[string]any)["inline"] != nil || atts[1].(map[string]any)["inline"] != true {
		t.Fatalf("attachments %v", atts)
	}
}
