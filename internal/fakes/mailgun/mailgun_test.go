package mailgun

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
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
		file = filepath.Join(dir, "mailgun.json")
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

func (g *rig) do(method, target, contentType string, body []byte, auth bool) (int, string) {
	g.t.Helper()
	r := httptest.NewRequest(method, "http://fake"+target, bytes.NewReader(body))
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	if auth {
		r.SetBasicAuth("api", "key-doppel")
	}
	w := httptest.NewRecorder()
	g.f.ServeHTTP(w, r)
	if got := w.Header().Get("Date"); got != clock.UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT") {
		g.t.Fatalf("HTTP Date: %q", got)
	}
	return w.Code, w.Body.String()
}

func (g *rig) form(path string, v url.Values) (int, map[string]any) {
	g.t.Helper()
	code, body := g.do("POST", path, "application/x-www-form-urlencoded", []byte(v.Encode()), true)
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		g.t.Fatalf("%s: %d %s", path, code, body)
	}
	return code, out
}

func emails(t *testing.T, calls []record.Call) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, c := range calls {
		if section, items, ok := Kind.Entries(c); ok && section == "emails" {
			out = append(out, items...)
		}
	}
	return normalize(t, out).([]map[string]any)
}

func normalize(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if _, isList := v.([]map[string]any); isList {
		var out []map[string]any
		json.Unmarshal(b, &out)
		return out
	}
	var out any
	json.Unmarshal(b, &out)
	return out
}

func same(t *testing.T, got, want any) {
	t.Helper()
	g, w := normalize(t, got), normalize(t, want)
	if !reflect.DeepEqual(g, w) {
		gb, _ := json.MarshalIndent(g, "", " ")
		wb, _ := json.MarshalIndent(w, "", " ")
		t.Fatalf("got\n%s\nwant\n%s", gb, wb)
	}
}

func TestSend(t *testing.T) {
	g := newRig(t, "")
	code, out := g.form("/v3/mg.example.com/messages", url.Values{
		"from":           {"Booking <bookings@mg.example.com>"},
		"to":             {"Ada Lovelace <ada@example.com>, bob@example.com"},
		"cc":             {"carol@example.com"},
		"bcc":            {"audit@example.com"},
		"subject":        {"Booking confirmed"},
		"text":           {"See you soon."},
		"html":           {"<p>See you soon.</p>"},
		"h:Reply-To":     {"support@example.com"},
		"h:X-Booking":    {"42"},
		"v:booking-id":   {"42"},
		"o:tag":          {"booking", "confirmation"},
		"o:tracking":     {"no"},
		"o:deliverytime": {"Mon, 05 Jan 2026 10:00:00 +0000"},
	})
	if code != 200 || out["id"] != "<20260105090000.000001@mg.example.com>" || out["message"] != "Queued. Thank you." {
		t.Fatalf("%d %v", code, out)
	}
	same(t, emails(t, g.finish()), []map[string]any{{
		"from":         "Booking <bookings@mg.example.com>",
		"to":           []string{"Ada Lovelace <ada@example.com>", "bob@example.com"},
		"cc":           []string{"carol@example.com"},
		"bcc":          []string{"audit@example.com"},
		"subject":      "Booking confirmed",
		"text":         "See you soon.",
		"html":         "<p>See you soon.</p>",
		"reply_to":     []string{"support@example.com"},
		"headers":      map[string]any{"X-Booking": "42"},
		"metadata":     map[string]any{"booking-id": "42"},
		"tags":         []string{"booking", "confirmation"},
		"options":      map[string]any{"tracking": "no"},
		"scheduled_at": "2026-01-05T10:00:00Z",
	}})
}

func multipartBody(t *testing.T, fields [][2]string, files [][3]string) (string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, f := range fields {
		mw.WriteField(f[0], f[1])
	}
	for _, f := range files {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", `form-data; name="`+f[0]+`"; filename="`+f[1]+`"`)
		h.Set("Content-Type", "application/pdf")
		if strings.HasSuffix(f[1], ".png") {
			h.Set("Content-Type", "image/png")
		}
		if strings.HasSuffix(f[1], ".eml") {
			h.Set("Content-Type", "message/rfc822")
		}
		w, _ := mw.CreatePart(h)
		io.WriteString(w, f[2])
	}
	mw.Close()
	return mw.FormDataContentType(), buf.Bytes()
}

func TestSendMultipartWithFiles(t *testing.T) {
	g := newRig(t, "")
	ct, body := multipartBody(t, [][2]string{{"from", "a@mg.example.com"}, {"to", "b@example.com"}, {"subject", "Receipt"}, {"html", `<img src="cid:logo.png">`}},
		[][3]string{{"attachment", "receipt.pdf", "%PDF-1.4 fake"}, {"inline", "logo.png", "PNG"}})
	if code, out := g.do("POST", "/v3/mg.example.com/messages", ct, body, true); code != 200 {
		t.Fatalf("%d %s", code, out)
	}
	same(t, emails(t, g.finish()), []map[string]any{{
		"from": "a@mg.example.com", "to": []string{"b@example.com"}, "subject": "Receipt", "html": `<img src="cid:logo.png">`,
		"attachments": []map[string]any{
			{"filename": "receipt.pdf", "content_type": "application/pdf", "size": 13, "sha256": mailmsg.Digest([]byte("%PDF-1.4 fake"))},
			{"filename": "logo.png", "content_type": "image/png", "size": 3, "sha256": mailmsg.Digest([]byte("PNG")), "content_id": "logo.png", "inline": true},
		},
	}})
}

func TestBatchSend(t *testing.T) {
	g := newRig(t, "")
	code, out := g.form("/v3/mg.example.com/messages", url.Values{
		"from":                {"news@mg.example.com"},
		"to":                  {"ada@example.com", "Bob <bob@example.com>"},
		"subject":             {"Hello %recipient.name%"},
		"text":                {"Your id is %recipient.id%. %recipient.missing%"},
		"h:List-Unsubscribe":  {"<%recipient.unsubscribe%>"},
		"v:member":            {"%recipient.id%"},
		"o:tag":               {"bulk-email"},
		"recipient-variables": {`{"ada@example.com": {"name": "Ada", "id": 1, "unsubscribe": "https://x/u/1"}, "bob@example.com": {"name": "Bob", "id": 2, "unsubscribe": "https://x/u/2"}}`},
	})
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	same(t, emails(t, g.finish()), []map[string]any{
		{"from": "news@mg.example.com", "to": []string{"ada@example.com"}, "subject": "Hello Ada", "text": "Your id is 1. %recipient.missing%",
			"headers": map[string]any{"List-Unsubscribe": "<https://x/u/1>"}, "metadata": map[string]any{"member": "1"}, "tags": []string{"bulk-email"},
			"recipient_variables": map[string]any{"name": "Ada", "id": 1, "unsubscribe": "https://x/u/1"}},
		{"from": "news@mg.example.com", "to": []string{"Bob <bob@example.com>"}, "subject": "Hello Bob", "text": "Your id is 2. %recipient.missing%",
			"headers": map[string]any{"List-Unsubscribe": "<https://x/u/2>"}, "metadata": map[string]any{"member": "2"}, "tags": []string{"bulk-email"},
			"recipient_variables": map[string]any{"name": "Bob", "id": 2, "unsubscribe": "https://x/u/2"}},
	})
}

func TestTemplateSend(t *testing.T) {
	g := newRig(t, "")
	code, out := g.form("/v3/mg.example.com/messages", url.Values{
		"from": {"a@mg.example.com"}, "to": {"b@example.com"}, "subject": {"Welcome"},
		"template": {"welcome"}, "t:version": {"v2"}, "t:variables": {`{"name": "Ada", "n": 3}`},
	})
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	same(t, emails(t, g.finish()), []map[string]any{{
		"from": "a@mg.example.com", "to": []string{"b@example.com"}, "subject": "Welcome",
		"template": map[string]any{"name": "welcome", "version": "v2", "variables": map[string]any{"name": "Ada", "n": 3}},
	}})
}

func TestSendMIME(t *testing.T) {
	g := newRig(t, "")
	raw := "From: Booking <bookings@mg.example.com>\r\nTo: ada@example.com\r\nSubject: Hi\r\nMessage-ID: <x@client>\r\nDate: Mon, 05 Jan 2026 09:00:00 +0000\r\nX-Kind: test\r\n\r\nHello\r\n"
	ct, body := multipartBody(t, [][2]string{{"to", "ada@example.com"}, {"to", "audit@example.com"}, {"o:tag", "mime"}}, [][3]string{{"message", "message.eml", raw}})
	if code, out := g.do("POST", "/v3/mg.example.com/messages.mime", ct, body, true); code != 200 {
		t.Fatalf("%d %s", code, out)
	}
	same(t, emails(t, g.finish()), []map[string]any{{
		"from": "Booking <bookings@mg.example.com>", "to": []string{"ada@example.com"}, "bcc": []string{"audit@example.com"},
		"subject": "Hi", "text": "Hello", "headers": map[string]any{"X-Kind": "test"}, "tags": []string{"mime"},
	}})
	b, _ := os.ReadFile(g.file)
	var st state
	json.Unmarshal(b, &st)
	if m := st.Messages["<20260105090000.000001@mg.example.com>"]; m == nil || m.SentHeaders["Message-Id"] != "<x@client>" {
		t.Fatalf("state lacks the sent Message-ID:\n%s", b)
	}
}

func TestErrors(t *testing.T) {
	g := newRig(t, "")
	for _, c := range []struct {
		form url.Values
		want string
	}{
		{url.Values{"to": {"b@example.com"}, "text": {"x"}}, "'from' parameter is missing"},
		{url.Values{"from": {"a@x.com"}, "text": {"x"}}, "'to' parameter is missing"},
		{url.Values{"from": {"a@x.com"}, "to": {"not an address"}, "text": {"x"}}, "'to' parameter is not a valid address. please check documentation"},
		{url.Values{"from": {"a@x.com"}, "to": {"b@example.com"}}, "Need at least one of 'text', 'html', 'amp-html' or 'template' parameters specified"},
		{url.Values{"from": {"a@x.com"}, "to": {"b@example.com"}, "text": {"x"}, "o:bogus": {"1"}}, `doppel's fake Mailgun does not support the parameter "o:bogus"`},
		{url.Values{"from": {"a@x.com"}, "to": {"b@example.com"}, "text": {"x"}, "sender": {"1"}}, `doppel's fake Mailgun does not support the parameter "sender"`},
		{url.Values{"from": {"a@x.com"}, "to": {"b@example.com"}, "text": {"x"}, "recipient-variables": {"{"}}, "recipient-variables parameter is not a valid JSON"},
		{url.Values{"from": {"a@x.com"}, "to": {"b@example.com"}, "text": {"x"}, "o:deliverytime": {"tomorrow"}}, "o:deliverytime parameter is not a valid RFC 2822 date: tomorrow"},
	} {
		code, out := g.form("/v3/mg.example.com/messages", c.form)
		if code != 400 || out["message"] != c.want {
			t.Errorf("%v: %d %v, want %q", c.form, code, out, c.want)
		}
	}
	if code, body := g.do("GET", "/v3/domains", "", nil, true); code != 404 || !strings.Contains(body, "does not support GET /v3/domains") {
		t.Errorf("unknown route: %d %s", code, body)
	}
	if code, body := g.do("POST", "/v3/mg.example.com/messages", "application/x-www-form-urlencoded", []byte("from=a%40x.com"), false); code != 401 || body != "Forbidden" {
		t.Errorf("no auth: %d %s", code, body)
	}
	calls := g.finish()
	if len(calls) != 9 || len(emails(t, calls)) != 0 {
		t.Fatalf("calls: %+v", calls)
	}
	if g.rec.Strays() != 1 {
		t.Fatalf("strays: %d", g.rec.Strays())
	}
}

func (g *rig) events(target string) map[string]any {
	g.t.Helper()
	code, body := g.do("GET", target, "", nil, true)
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil || code != 200 {
		g.t.Fatalf("%s: %d %s", target, code, body)
	}
	return out
}

func eventList(out map[string]any) []string {
	var list []string
	for _, it := range out["items"].([]any) {
		m := it.(map[string]any)
		list = append(list, m["event"].(string)+" "+m["recipient"].(string))
	}
	return list
}

func TestEvents(t *testing.T) {
	g := newRig(t, "")
	g.form("/v3/mg.example.com/messages", url.Values{"from": {"a@mg.example.com"}, "to": {"ada@example.com, bob@example.com"}, "text": {"x"}, "o:tag": {"bulk-email", "blog-1"}, "v:email-id": {"e1"}})
	g.form("/v3/mg.example.com/messages", url.Values{"from": {"a@mg.example.com"}, "to": {"carol@example.com"}, "text": {"x"}, "o:deliverytime": {"Tue, 06 Jan 2026 09:00:00 +0000"}})
	g.form("/v3/other.example.com/messages", url.Values{"from": {"a@other.example.com"}, "to": {"dan@example.com"}, "text": {"x"}})

	all := g.events("/v3/mg.example.com/events?ascending=yes")
	if got := strings.Join(eventList(all), ", "); got != "accepted ada@example.com, delivered ada@example.com, accepted bob@example.com, delivered bob@example.com, accepted carol@example.com" {
		t.Fatalf("events: %s", got)
	}
	first := all["items"].([]any)[1].(map[string]any)
	same(t, first, map[string]any{
		"id": "doppelevent00000000002", "event": "delivered", "timestamp": float64(clock.Unix()), "log-level": "info",
		"recipient": "ada@example.com", "recipient-domain": "example.com", "tags": []string{"bulk-email", "blog-1"},
		"user-variables": map[string]any{"email-id": "e1"},
		"flags":          map[string]any{"is-authenticated": true, "is-test-mode": false, "is-routed": false, "is-big": false},
		"envelope":       map[string]any{"sender": "a@mg.example.com", "targets": "ada@example.com", "transport": "smtp"},
		"message": map[string]any{"headers": map[string]any{"to": "ada@example.com, bob@example.com", "message-id": "20260105090000.000001@mg.example.com", "from": "a@mg.example.com", "subject": ""},
			"attachments": []any{}},
		"delivery-status": map[string]any{"code": 250, "message": "OK", "description": "", "enhanced-code": "", "attempt-no": 1, "tls": true,
			"certificate-verified": true, "mx-host": "doppel-fake-mailgun", "session-seconds": 0, "utf8": true},
	})
	if got := eventList(g.events("/v3/mg.example.com/events")); got[0] != "accepted carol@example.com" {
		t.Fatalf("descending by default: %v", got)
	}

	q := url.Values{"event": {"delivered OR opened OR failed"}, "tags": {"bulk-email AND blog-1"}, "begin": {"1767603600"}, "ascending": {"yes"}, "limit": {"1"}}
	page := g.events("/v3/mg.example.com/events?" + q.Encode())
	var seen []string
	for i := 0; i < 5 && len(page["items"].([]any)) > 0; i++ {
		seen = append(seen, eventList(page)...)
		next := page["paging"].(map[string]any)["next"].(string)
		if !strings.HasPrefix(next, "http://fake/v3/mg.example.com/events/") {
			t.Fatalf("next: %s", next)
		}
		page = g.events(strings.TrimPrefix(next, "http://fake"))
	}
	if strings.Join(seen, ", ") != "delivered ada@example.com, delivered bob@example.com" {
		t.Fatalf("paged: %v", seen)
	}
	prev := page["paging"].(map[string]any)["previous"].(string)
	if got := eventList(g.events(strings.TrimPrefix(prev, "http://fake"))); len(got) != 1 || got[0] != "delivered bob@example.com" {
		t.Fatalf("previous: %v", got)
	}
	if got := eventList(g.events("/v3/mg.example.com/events?recipient=carol%40example.com")); len(got) != 1 {
		t.Fatalf("by recipient: %v", got)
	}
	if got := eventList(g.events("/v3/mg.example.com/events?event=NOT+accepted&message-id=20260105090000.000001%40mg.example.com")); len(got) != 2 {
		t.Fatalf("NOT and message-id: %v", got)
	}
	for target, want := range map[string]string{
		"/v3/mg.example.com/events?limit=301":      "Limit can not be greater than 300",
		"/v3/mg.example.com/events?list=x":         `doppel's fake Mailgun does not support the events parameter "list"`,
		"/v3/mg.example.com/events?event=(a+OR+b)": "Invalid filter expression for event: doppel's fake Mailgun does not support parentheses",
	} {
		code, body := g.do("GET", target, "", nil, true)
		var out map[string]any
		json.Unmarshal([]byte(body), &out)
		if code != 400 || out["message"] != want {
			t.Errorf("%s: %d %s", target, code, body)
		}
	}
	g.finish()
}

func TestStateContinues(t *testing.T) {
	g := newRig(t, "")
	g.form("/v3/mg.example.com/messages", url.Values{"from": {"a@mg.example.com"}, "to": {"b@example.com"}, "text": {"x"}})
	g.finish()
	legacy, err := json.MarshalIndent(g.f.data, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(g.file, legacy, 0o644); err != nil {
		t.Fatal(err)
	}
	h := newRig(t, g.file)
	const html = "<p>A & B</p>"
	_, out := h.form("/v3/mg.example.com/messages", url.Values{"from": {"a@mg.example.com"}, "to": {"b@example.com"}, "html": {html}})
	if out["id"] != "<20260105090000.000002@mg.example.com>" {
		t.Fatalf("id: %v", out)
	}
	if got := eventList(h.events("/v3/mg.example.com/events?ascending=yes")); len(got) != 4 {
		t.Fatalf("events: %v", got)
	}
	h.finish()
	data, err := os.ReadFile(h.file)
	if err != nil || !bytes.Contains(data, []byte(html)) {
		t.Fatalf("expected literal HTML in the saved batch, read error: %v", err)
	}
	reopened := newRig(t, g.file)
	same(t, reopened.f.data, h.f.data)
	reopened.finish()
}

func TestBatchSubstitutionPreservesLiteralTextAndJSONValues(t *testing.T) {
	got := Emails(map[string]any{
		"to":   []any{"ada@example.com", "bob@example.com"},
		"text": "Hi %recipient.name%%recipient.id%! %recipient.missing% / %recipient.bad key%",
		"html": "<p>%recipient.data% %recipient.ok%</p>",
		"recipient-variables": `{
			"ada@example.com": {"name":"%recipient.id%", "id":9007199254740993, "data":{"url":"?a=1&b=2"}, "ok":true},
			"bob@example.com": {"name":"Bob", "id":null, "data":[1,"<x>"], "ok":false}
		}`,
	})
	if len(got) != 2 {
		t.Fatalf("got %d emails", len(got))
	}
	for i, want := range []struct{ text, html string }{
		{"Hi %recipient.id%9007199254740993! %recipient.missing% / %recipient.bad key%", `<p>{"url":"?a=1&b=2"} true</p>`},
		{"Hi Bob! %recipient.missing% / %recipient.bad key%", `<p>[1,"<x>"] false</p>`},
	} {
		if got[i]["text"] != want.text || got[i]["html"] != want.html {
			t.Errorf("recipient %d: text %q, html %q", i, got[i]["text"], got[i]["html"])
		}
	}
}

func TestBatchReplyToAndRepeatedEventFilters(t *testing.T) {
	g := newRig(t, "")
	g.form("/v3/mg.example.com/messages", url.Values{"from": {"a@example.com"}, "to": {"ada@example.com", "bob@example.com"},
		"text": {"Hi %recipient.name%"}, "h:Reply-To": {"%recipient.name% <reply@example.com>"},
		"h:MESSAGE-ID": {"<%recipient.uuid%@sdk>"}, "o:tag": {"one", "two"},
		"recipient-variables": {`{"ada@example.com":{"name":"Ada","uuid":"a"},"bob@example.com":{"name":"Bob","uuid":"b"}}`}})
	if got := eventList(g.events("/v3/mg.example.com/events?event=delivered&tags=one&tags=absent")); len(got) != 0 {
		t.Fatalf("repeated filters must AND: %v", got)
	}
	ev := g.events("/v3/mg.example.com/events?event=delivered&tags=one&tags=two&ascending=yes")
	for i, want := range []string{"20260105090000.000001@mg.example.com", "20260105090000.000001@mg.example.com"} {
		item := ev["items"].([]any)[i].(map[string]any)
		if got := item["message"].(map[string]any)["headers"].(map[string]any)["message-id"]; got != want {
			t.Errorf("message-id: %v", got)
		}
	}
	got := emails(t, g.finish())
	for i, want := range []string{"Ada <reply@example.com>", "Bob <reply@example.com>"} {
		if got[i]["reply_to"].([]any)[0] != want {
			t.Errorf("reply-to: %v", got[i])
		}
	}
}

func TestRejectsInvalidVariableObjectsAndOptions(t *testing.T) {
	g := newRig(t, "")
	for k, v := range map[string]string{"recipient-variables": `{"a@example.com":true}`, "t:variables": `[]`, "o:tracking": "anything", "o:testmode": "anything"} {
		form := url.Values{"from": {"a@example.com"}, "to": {"b@example.com"}, "text": {"x"}, k: {v}}
		if code, out := g.form("/v3/mg.example.com/messages", form); code != 400 {
			t.Errorf("%s: %d %v", k, code, out)
		}
	}
	if got := emails(t, g.finish()); len(got) != 0 {
		t.Fatalf("invalid sends became emails: %v", got)
	}
}

func TestMIMEEnvelope(t *testing.T) {
	g := newRig(t, "")
	raw := "From: shop@mg.example.com\r\nTo: ann@example.com, Bob <bob@example.com>\r\nBcc: eve@example.com\r\nSubject: Hi\r\n\r\nx"
	for _, to := range []url.Values{
		{"to": {"ann@example.com, bob@example.com", "Eve <eve@example.com>"}},
		{"to": {"ann@example.com", "Audit <audit@example.com>"}},
	} {
		to.Set("message", raw)
		if code, out := g.form("/v3/mg.example.com/messages.mime", to); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
	}
	_, body := g.do("GET", "/v3/mg.example.com/events?event=delivered&ascending=yes", "", nil, true)
	var events struct{ Items []struct{ Recipient string } }
	json.Unmarshal([]byte(body), &events)
	var delivered []string
	for _, e := range events.Items {
		delivered = append(delivered, e.Recipient)
	}
	if want := []string{"ann@example.com", "bob@example.com", "eve@example.com", "ann@example.com", "audit@example.com"}; !reflect.DeepEqual(delivered, want) {
		t.Fatalf("delivered to %v, want %v", delivered, want)
	}
	var found struct{ Emails []map[string]any }
	_, body = g.do("GET", "/_doppel/sent?to=bob@example.com", "", nil, false)
	json.Unmarshal([]byte(body), &found)
	if len(found.Emails) != 1 || found.Emails[0]["not_sent_to"] != nil {
		t.Fatalf("sent to bob: %s", body)
	}
	to := []string{"ann@example.com", "Bob <bob@example.com>"}
	same(t, emails(t, g.finish()), []map[string]any{
		{"from": "shop@mg.example.com", "to": to, "bcc": []string{"Eve <eve@example.com>"}, "subject": "Hi", "text": "x"},
		{"from": "shop@mg.example.com", "to": to, "bcc": []string{"eve@example.com", "Audit <audit@example.com>"}, "not_sent_to": []string{"bob@example.com", "eve@example.com"}, "subject": "Hi", "text": "x"},
	})
}

func TestMIMEEnvelopeOfOldRecording(t *testing.T) {
	_, items, _ := Kind.Entries(record.Call{Service: "mailgun", Kind: record.Request, Method: "POST", Path: "/v3/mg.example.com/messages.mime", Status: 200, Request: map[string]any{
		"to":      []any{"ann@example.com", "Audit <Audit@Example.com>"},
		"message": map[string]any{"to": []any{"ann@example.com", "bob@example.com"}, "bcc": []any{"audit@example.com"}, "subject": "Hi"},
	}})
	same(t, items, []map[string]any{{"to": []string{"ann@example.com", "bob@example.com"}, "bcc": []string{"Audit <Audit@Example.com>"}, "not_sent_to": []string{"bob@example.com"}, "subject": "Hi"}})
}
