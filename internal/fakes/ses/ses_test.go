package ses

import (
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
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
		file = filepath.Join(dir, "ses.json")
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

const sig = "AWS4-HMAC-SHA256 Credential=AKIDOPPEL/20260105/us-east-1/ses/aws4_request, SignedHeaders=host, Signature=00"

func (g *rig) do(method, path, contentType, body string, signed bool) (int, string, string) {
	g.t.Helper()
	r := httptest.NewRequest(method, "http://fake"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", contentType)
	if signed {
		r.Header.Set("Authorization", sig)
	}
	w := httptest.NewRecorder()
	g.f.ServeHTTP(w, r)
	if got := w.Header().Get("Date"); got != clock.UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT") {
		g.t.Fatalf("HTTP Date: %q", got)
	}
	return w.Code, w.Header().Get("X-Amzn-ErrorType"), w.Body.String()
}

func (g *rig) v2(body any) (int, string, map[string]any) {
	g.t.Helper()
	b, _ := json.Marshal(body)
	code, errType, out := g.do("POST", v2Path, "application/json", string(b), true)
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		g.t.Fatalf("%d %s", code, out)
	}
	return code, errType, m
}

func (g *rig) v1(form url.Values) (int, string) {
	g.t.Helper()
	form.Set("Version", "2010-12-01")
	code, _, out := g.do("POST", "/", "application/x-www-form-urlencoded; charset=utf-8", form.Encode(), true)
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

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

const firstID = "0100019b8d627a80-00000000-0000-4000-8000-000000000001-000000"

func TestV2Simple(t *testing.T) {
	g := newRig(t, "")
	code, _, out := g.v2(obj{
		"FromEmailAddress": "Booking <bookings@example.com>",
		"Destination":      obj{"ToAddresses": list{"Ada Lovelace <ada@example.com>"}, "CcAddresses": list{"carol@example.com"}, "BccAddresses": list{"audit@example.com"}},
		"ReplyToAddresses": list{"support@example.com"},
		"Content": obj{"Simple": obj{
			"Subject": obj{"Data": "Booking confirmed", "Charset": "UTF-8"},
			"Body":    obj{"Text": obj{"Data": "See you"}, "Html": obj{"Data": "<p>See you</p>"}},
			"Headers": list{obj{"Name": "X-Booking", "Value": "42"}},
			"Attachments": list{obj{"FileName": "receipt.pdf", "ContentType": "application/pdf", "RawContent": b64("%PDF-1.4 fake")},
				obj{"FileName": "logo.png", "ContentType": "image/png", "RawContent": b64("PNG"), "ContentDisposition": "INLINE", "ContentId": "logo"}},
		}},
		"EmailTags":            list{obj{"Name": "kind", "Value": "booking"}},
		"ConfigurationSetName": "default",
	})
	if code != 200 || out["MessageId"] != firstID {
		t.Fatalf("%d %v", code, out)
	}
	same(t, emails(t, g.finish()), []obj{{
		"from": "Booking <bookings@example.com>", "to": list{"Ada Lovelace <ada@example.com>"}, "cc": list{"carol@example.com"},
		"bcc": list{"audit@example.com"}, "reply_to": list{"support@example.com"}, "subject": "Booking confirmed", "text": "See you",
		"html": "<p>See you</p>", "headers": obj{"X-Booking": "42"}, "tags": list{obj{"name": "kind", "value": "booking"}},
		"options": obj{"ConfigurationSetName": "default"},
		"attachments": list{
			obj{"filename": "receipt.pdf", "content_type": "application/pdf", "size": 13, "sha256": mailmsg.Digest([]byte("%PDF-1.4 fake"))},
			obj{"filename": "logo.png", "content_type": "image/png", "size": 3, "sha256": mailmsg.Digest([]byte("PNG")), "content_id": "logo", "inline": true},
		},
	}})
}

const rawMessage = "From: Booking <bookings@example.com>\r\nTo: ada@example.com\r\nSubject: Raw\r\nMessage-ID: <random@client>\r\nDate: Mon, 05 Jan 2026 09:00:00 +0000\r\n\r\nHello\r\n"

func TestV2RawAndTemplate(t *testing.T) {
	g := newRig(t, "")
	if code, _, out := g.v2(obj{"Destination": obj{"ToAddresses": list{"ada@example.com"}, "BccAddresses": list{"audit@example.com"}}, "Content": obj{"Raw": obj{"Data": b64(rawMessage)}}}); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	if code, _, out := g.v2(obj{"FromEmailAddress": "a@example.com", "Destination": obj{"ToAddresses": list{"bob@example.com"}},
		"Content": obj{"Template": obj{"TemplateName": "welcome", "TemplateData": `{"name":"Bob","n":2}`}}}); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	calls := g.finish()
	same(t, emails(t, calls), []obj{
		{"from": "Booking <bookings@example.com>", "to": list{"ada@example.com"}, "bcc": list{"audit@example.com"}, "subject": "Raw", "text": "Hello"},
		{"from": "a@example.com", "to": list{"bob@example.com"}, "subject": nil, "template": obj{"name": "welcome", "variables": obj{"name": "Bob", "n": 2}}},
	})
	if b, _ := json.Marshal(calls); strings.Contains(string(b), "random@client") {
		t.Fatalf("the client's Message-ID is in the recording: %s", b)
	}
	if b, _ := os.ReadFile(g.file); !strings.Contains(string(b), "random@client") {
		t.Fatalf("the state lacks the client's Message-ID: %s", b)
	}
}

func TestV1(t *testing.T) {
	g := newRig(t, "")
	code, out := g.v1(url.Values{"Action": {"SendEmail"}, "Source": {"Booking <bookings@example.com>"},
		"Destination.ToAddresses.member.1": {"ada@example.com"}, "Destination.ToAddresses.member.2": {"bob@example.com"},
		"ReplyToAddresses.member.1": {"support@example.com"}, "Message.Subject.Data": {"Hi"}, "Message.Body.Text.Data": {"Hello"},
		"Message.Body.Html.Data": {"<p>Hello</p>"}, "Tags.member.1.Name": {"kind"}, "Tags.member.1.Value": {"booking"}, "ConfigurationSetName": {"default"}})
	want := `<SendEmailResponse xmlns="http://ses.amazonaws.com/doc/2010-12-01/"><SendEmailResult><MessageId>` + firstID +
		`</MessageId></SendEmailResult><ResponseMetadata><RequestId>00000000-0000-4000-8000-000000000001</RequestId></ResponseMetadata></SendEmailResponse>`
	if code != 200 || out != want {
		t.Fatalf("%d %s", code, out)
	}
	if code, out := g.v1(url.Values{"Action": {"SendRawEmail"}, "Destinations.member.1": {"ada@example.com"}, "RawMessage.Data": {b64(rawMessage)}}); code != 200 || !strings.Contains(out, "<SendRawEmailResult>") {
		t.Fatalf("%d %s", code, out)
	}
	if code, out := g.v1(url.Values{"Action": {"SendTemplatedEmail"}, "Source": {"a@example.com"}, "Destination.ToAddresses.member.1": {"bob@example.com"},
		"Template": {"welcome"}, "TemplateData": {`{"name":"Bob"}`}}); code != 200 {
		t.Fatalf("%d %s", code, out)
	}
	same(t, emails(t, g.finish()), []obj{
		{"from": "Booking <bookings@example.com>", "to": list{"ada@example.com", "bob@example.com"}, "reply_to": list{"support@example.com"},
			"subject": "Hi", "text": "Hello", "html": "<p>Hello</p>", "tags": list{obj{"name": "kind", "value": "booking"}}, "options": obj{"ConfigurationSetName": "default"}},
		{"from": "Booking <bookings@example.com>", "to": list{"ada@example.com"}, "subject": "Raw", "text": "Hello"},
		{"from": "a@example.com", "to": list{"bob@example.com"}, "subject": nil, "template": obj{"name": "welcome", "variables": obj{"name": "Bob"}}},
	})
}

func TestErrors(t *testing.T) {
	g := newRig(t, "")
	for _, c := range []struct {
		body    any
		errType string
		msg     string
	}{
		{obj{"Destination": obj{"ToAddresses": list{"a@example.com"}}, "Content": obj{"Simple": obj{"Subject": obj{"Data": "x"}, "Body": obj{"Text": obj{"Data": "x"}}}}}, "BadRequestException", "Value null at 'fromEmailAddress'"},
		{obj{"FromEmailAddress": "a@example.com", "Content": obj{"Simple": obj{"Subject": obj{"Data": "x"}, "Body": obj{"Text": obj{"Data": "x"}}}}}, "BadRequestException", "Missing destination"},
		{obj{"FromEmailAddress": "a@example.com", "Destination": obj{"ToAddresses": list{"nope"}}, "Content": obj{"Simple": obj{}}}, "BadRequestException", "Illegal address"},
		{obj{"FromEmailAddress": "a@example.com", "Destination": obj{"ToAddresses": list{"a@example.com"}}, "Content": obj{}}, "BadRequestException", "exactly one of Simple, Raw or Template"},
		{obj{"FromEmailAddress": "a@example.com", "Destination": obj{"ToAddresses": list{"a@example.com"}}, "Content": obj{"Simple": obj{"Subject": obj{"Data": "x"}, "Body": obj{}}}}, "BadRequestException", "Member must contain Text or Html"},
		{obj{"FromEmailAddress": "a@example.com", "Destination": obj{"ToAddresses": list{"a@example.com"}}, "Content": obj{"Template": obj{"TemplateName": "t", "TemplateData": "{"}}}, "BadRequestException", "TemplateData is not valid JSON."},
		{obj{"FromEmailAddress": "a@example.com", "EndpointId": "x", "Content": obj{}}, "BadRequestException", `does not support the field "EndpointId"`},
		{obj{"Content": obj{"Raw": obj{"Data": b64("To: a@example.com\r\n\r\nx")}}}, "MessageRejected", "Missing required header 'From'."},
	} {
		code, errType, out := g.v2(c.body)
		if code != 400 || errType != c.errType || !strings.Contains(out["message"].(string), c.msg) {
			t.Errorf("%v: %d %s %v", c.body, code, errType, out)
		}
	}
	if code, errType, _ := g.do("POST", "/v2/email/outbound-bulk-emails", "application/json", "{}", true); code != 404 || errType != "NotFoundException" {
		t.Errorf("unknown v2 route: %d %s", code, errType)
	}
	for form, want := range map[string]string{
		"Action=SendEmail&Destination.ToAddresses.member.1=a%40example.com&Message.Subject.Data=x&Message.Body.Text.Data=x": "<Code>ValidationError</Code>",
		"Action=SendEmail&Source=a%40example.com&Message.Subject.Data=x&Message.Body.Text.Data=x":                           "<Code>InvalidParameterValue</Code><Message>Missing destination",
		"Action=SendBulkTemplatedEmail":                   "<Code>InvalidAction</Code>",
		"Action=SendEmail&Source=a%40example.com&Bogus=1": "<Code>InvalidParameterValue</Code><Message>doppel&#39;s fake SES does not support the parameter &#34;Bogus&#34; for SendEmail",
		"Action=SendRawEmail&RawMessage.Data=%25%25%25":   "<Code>InvalidParameterValue</Code><Message>RawMessage.Data must be base64-encoded.",
		"Action=SendTemplatedEmail&Source=a%40example.com&Destination.ToAddresses.member.1=b%40example.com&Template=t&TemplateData=%7B": "<Code>InvalidTemplateData</Code>",
	} {
		code, _, out := g.do("POST", "/", "application/x-www-form-urlencoded", form+"&Version=2010-12-01", true)
		if code != 400 || !strings.Contains(out, want) || !strings.HasPrefix(out, `<ErrorResponse xmlns="http://ses.amazonaws.com/doc/2010-12-01/"><Error><Type>Sender</Type>`) {
			t.Errorf("%s: %d %s", form, code, out)
		}
	}
	if code, errType, _ := g.do("POST", v2Path, "application/json", "{}", false); code != 403 || errType != "MissingAuthenticationTokenException" {
		t.Errorf("unsigned: %d %s", code, errType)
	}
	calls := g.finish()
	if len(calls) != 15 || len(emails(t, calls)) != 0 || g.rec.Strays() != 1 {
		t.Fatalf("calls %d emails %d strays %d", len(calls), len(emails(t, calls)), g.rec.Strays())
	}
}

func TestStateContinues(t *testing.T) {
	body := obj{"FromEmailAddress": "a@example.com", "Destination": obj{"ToAddresses": list{"b@example.com"}},
		"Content": obj{"Simple": obj{"Subject": obj{"Data": "x"}, "Body": obj{"Text": obj{"Data": "x"}}}}}
	g := newRig(t, "")
	g.v2(body)
	g.finish()
	h := newRig(t, g.file)
	if _, _, out := h.v2(body); out["MessageId"] != strings.Replace(firstID, "000000000001-", "000000000002-", 1) {
		t.Fatalf("%v", out)
	}
	h.finish()
}

func TestRejectsUnsupportedNestedFieldsAndRawDestinations(t *testing.T) {
	g := newRig(t, "")
	for _, content := range []obj{
		{"Raw": obj{"Data": b64(rawMessage), "Ignored": true}},
		{"Simple": obj{"Subject": obj{"Data": "x"}, "Body": obj{"Text": obj{"Data": "x"}, "Ignored": true}}},
		{"Simple": obj{"Subject": obj{"Data": "x"}, "Body": obj{"Text": obj{"Data": "x"}}, "Headers": "ignored"}},
		{"Simple": obj{"Subject": obj{"Data": "x"}, "Body": obj{"Text": obj{"Data": "x"}}, "Attachments": list{obj{"FileName": "a.txt", "RawContent": "eA==", "Ignored": true}}}},
	} {
		if code, _, out := g.v2(obj{"FromEmailAddress": "a@example.com", "Destination": obj{"ToAddresses": list{"b@example.com"}}, "Content": content}); code != 400 {
			t.Errorf("%v: %d %v", content, code, out)
		}
	}
	for _, raw := range []string{"From: a@example.com\r\nSubject: No destination\r\n\r\nx", "invalid MIME"} {
		if code, _, out := g.v2(obj{"FromEmailAddress": "a@example.com", "Content": obj{"Raw": obj{"Data": b64(raw)}}}); code != 400 {
			t.Errorf("v2 raw: %d %v", code, out)
		}
		if code, out := g.v1(url.Values{"Action": {"SendRawEmail"}, "Source": {"a@example.com"}, "RawMessage.Data": {b64(raw)}}); code != 400 {
			t.Errorf("v1 raw: %d %s", code, out)
		}
	}
	for _, index := range []string{"0", "2"} {
		if code, out := g.v1(url.Values{"Action": {"SendEmail"}, "Source": {"a@example.com"}, "Destination.ToAddresses.member." + index: {"b@example.com"}, "Message.Subject.Data": {"x"}, "Message.Body.Text.Data": {"x"}}); code != 400 {
			t.Errorf("list index %s: %d %s", index, code, out)
		}
	}
	if code, _, _ := g.do("POST", v2Path, "application/json", `{} {}`, true); code != 400 {
		t.Fatalf("trailing JSON: %d", code)
	}
	if got := emails(t, g.finish()); len(got) != 0 {
		t.Fatalf("invalid sends became emails: %v", got)
	}
}

func TestV1EmptyLists(t *testing.T) {
	g := newRig(t, "")
	const form = "application/x-www-form-urlencoded"
	const version = "&Version=2010-12-01"
	for _, body := range []string{
		"Action=SendEmail&Source=shop%40example.com&Destination.ToAddresses.member.1=ann%40example.com&Destination.CcAddresses=&Destination.BccAddresses=&Message.Subject.Data=Hi&Message.Body.Text.Data=x&ReplyToAddresses=&Tags=",
		"Action=SendEmail&Destination.ToAddresses.member.1=ann%40example.com&Message.Body.Text.Data=x&Message.Subject.Data=Hi&Source=shop%40example.com",
		"Action=SendTemplatedEmail&Destination.BccAddresses=&Destination.CcAddresses=&Destination.ToAddresses.member.1=ann%40example.com&ReplyToAddresses=&Source=shop%40example.com&Tags=&Template=t&TemplateData=%7B%7D",
		"Action=SendRawEmail&Destinations=&Tags=&RawMessage.Data=" + url.QueryEscape(b64(rawMessage)),
	} {
		if code, _, out := g.do("POST", "/", form, body+version, true); code != 200 {
			t.Errorf("%s: %d %s", body, code, out)
		}
	}
	for body, want := range map[string]string{
		"Action=SendEmail&Source=a%40example.com&Destination.ToAddresses=&Message.Subject.Data=x&Message.Body.Text.Data=x":                                                  "Missing destination",
		"Action=SendEmail&Source=a%40example.com&Destination.ToAddresses=b%40example.com&Message.Subject.Data=x&Message.Body.Text.Data=x":                                   "does not support the parameter",
		"Action=SendEmail&Source=a%40example.com&Destination.ToAddresses=&Destination.ToAddresses.member.1=b%40example.com&Message.Subject.Data=x&Message.Body.Text.Data=x": "both empty and with members",
		"Action=SendRawEmail&Destination.ToAddresses=&RawMessage.Data=" + url.QueryEscape(b64(rawMessage)):                                                                  "does not support the parameter",
	} {
		if code, _, out := g.do("POST", "/", form, body+version, true); code != 400 || !strings.Contains(out, want) {
			t.Errorf("%s: %d %s", body, code, out)
		}
	}
	got := emails(t, g.finish())
	if len(got) != 4 {
		t.Fatalf("%d emails, want 4: %v", len(got), got)
	}
	same(t, got[0], got[1])
	same(t, got[0], obj{"from": "shop@example.com", "to": list{"ann@example.com"}, "subject": "Hi", "text": "x"})
}

func TestRawEnvelope(t *testing.T) {
	raw := func(bcc string) string {
		return b64("From: shop@example.com\r\nTo: ann@example.com, Bob <bob@example.com>\r\n" + bcc + "Subject: Hi\r\n\r\nx")
	}
	for _, c := range []struct {
		bcc  string
		sent []string
		want obj
	}{
		{"", []string{"ann@example.com", "bob@example.com"}, obj{}},
		{"", nil, obj{}},
		{"", []string{"ann@example.com"}, obj{"not_sent_to": list{"bob@example.com"}}},
		{"Bcc: eve@example.com\r\n", nil, obj{"bcc": list{"eve@example.com"}}},
		{"Bcc: eve@example.com\r\n", []string{"ann@example.com", "bob@example.com", "audit@example.com"}, obj{"bcc": list{"eve@example.com", "audit@example.com"}, "not_sent_to": list{"eve@example.com"}}},
	} {
		c.want["from"], c.want["to"], c.want["subject"], c.want["text"] = "shop@example.com", list{"ann@example.com", "Bob <bob@example.com>"}, "Hi", "x"
		g := newRig(t, "")
		body := obj{"Content": obj{"Raw": obj{"Data": raw(c.bcc)}}}
		form := url.Values{"Action": {"SendRawEmail"}, "RawMessage.Data": {raw(c.bcc)}}
		if c.sent != nil {
			body["Destination"] = obj{"ToAddresses": c.sent}
		}
		for i, a := range c.sent {
			form.Set("Destinations.member."+itoa(i+1), a)
		}
		if code, _, out := g.v2(body); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		if code, out := g.v1(form); code != 200 {
			t.Fatalf("%d %s", code, out)
		}
		same(t, emails(t, g.finish()), []obj{c.want, c.want})
	}
}

func TestRawEnvelopeOfOldRecording(t *testing.T) {
	_, items, _ := Kind.Entries(record.Call{Service: "ses", Kind: record.Request, Method: "POST", Path: v2Path, Status: 200, Request: obj{
		"Destination": obj{"ToAddresses": list{"ann@example.com"}, "BccAddresses": list{"audit@example.com"}},
		"Content":     obj{"Raw": obj{"Message": obj{"to": list{"ann@example.com", "bob@example.com"}, "bcc": list{"audit@example.com"}, "subject": "Hi"}}},
	}})
	same(t, items, []obj{{"to": list{"ann@example.com", "bob@example.com"}, "bcc": list{"audit@example.com"}, "subject": "Hi", "not_sent_to": list{"bob@example.com"}}})
}
