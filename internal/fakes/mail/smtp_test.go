package mail

import (
	"encoding/base64"
	"encoding/json"
	"net"
	"net/smtp"
	"net/textproto"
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

type fixture struct {
	t     *testing.T
	dir   string
	rec   *record.Recorder
	act   *record.Activity
	fake  *SMTP
	addr  string
	calls []record.Call
}

func start(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	rec, err := record.Create(filepath.Join(dir, "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	act := record.NewActivity()
	f, err := NewSMTP(filepath.Join(dir, "mail.json"), func() time.Time { return clock }, rec, act)
	if err != nil {
		t.Fatal(err)
	}
	host, port := f.Addr()
	fx := &fixture{t: t, dir: dir, rec: rec, act: act, fake: f, addr: net.JoinHostPort(host, port)}
	t.Cleanup(func() { fx.stop() })
	return fx
}

func (fx *fixture) stop() []record.Call {
	fx.t.Helper()
	if fx.fake == nil {
		return fx.calls
	}
	if err := fx.fake.Close(); err != nil {
		fx.t.Fatal(err)
	}
	fx.fake = nil
	fx.rec.Close()
	calls, err := record.Load(filepath.Join(fx.dir, "calls.jsonl"))
	if err != nil {
		fx.t.Fatal(err)
	}
	fx.calls = calls
	return calls
}

func (fx *fixture) dial() *textproto.Conn {
	fx.t.Helper()
	c, err := textproto.Dial("tcp", fx.addr)
	if err != nil {
		fx.t.Fatal(err)
	}
	fx.t.Cleanup(func() { c.Close() })
	fx.expect(c, 220)
	return c
}

func (fx *fixture) expect(c *textproto.Conn, code int) string {
	fx.t.Helper()
	_, msg, err := c.ReadResponse(code)
	if err != nil {
		fx.t.Fatalf("want %d: %v", code, err)
	}
	return msg
}

func (fx *fixture) cmd(c *textproto.Conn, code int, format string, args ...any) string {
	fx.t.Helper()
	if err := c.PrintfLine(format, args...); err != nil {
		fx.t.Fatal(err)
	}
	return fx.expect(c, code)
}

func sent(calls []record.Call) []map[string]any {
	var out []map[string]any
	for _, c := range calls {
		if c.Method == "SMTP" && c.Path == "DATA" && c.Status == 250 {
			out = append(out, c.Request.(map[string]any))
		}
	}
	return out
}

func normalize(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestEHLOAdvertisesExtensionsButNotSTARTTLS(t *testing.T) {
	fx := start(t)
	c := fx.dial()
	msg := fx.cmd(c, 250, "EHLO app.local")
	for _, ext := range []string{"PIPELINING", "8BITMIME", "SIZE 33554432", "AUTH PLAIN LOGIN"} {
		if !strings.Contains(msg, ext) {
			t.Fatalf("EHLO reply lacks %s:\n%s", ext, msg)
		}
	}
	if strings.Contains(msg, "STARTTLS") {
		t.Fatalf("EHLO must not offer STARTTLS:\n%s", msg)
	}
	if msg := fx.cmd(c, 502, "STARTTLS"); !strings.Contains(msg, "turn TLS off") {
		t.Fatalf("STARTTLS reply: %s", msg)
	}
	fx.cmd(c, 250, "NOOP")
	fx.cmd(c, 221, "QUIT")
}

func TestNetSMTPClientSendsTwoMessages(t *testing.T) {
	fx := start(t)
	c, err := smtp.Dial(fx.addr)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Hello("app.local"); err != nil {
		t.Fatal(err)
	}
	host, _ := fx.fake.Addr()
	if err := c.Auth(smtp.PlainAuth("", "user", "any password", host)); err != nil {
		t.Fatal(err)
	}
	for i, body := range []string{"first\r\n.leading dot\r\n..two dots\r\n", "second"} {
		if err := c.Mail("app@example.com"); err != nil {
			t.Fatal(err)
		}
		if err := c.Rcpt("ada@example.com"); err != nil {
			t.Fatal(err)
		}
		w, err := c.Data()
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte("From: App <app@example.com>\r\nTo: ada@example.com\r\nSubject: Message " + string(rune('1'+i)) + "\r\n\r\n" + body))
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Quit(); err != nil {
		t.Fatal(err)
	}
	got := sent(fx.stop())
	if len(got) != 2 {
		t.Fatalf("sent %v", got)
	}
	if got[0]["text"] != "first\n.leading dot\n..two dots" || got[1]["text"] != "second" {
		t.Fatalf("bodies: %q, %q", got[0]["text"], got[1]["text"])
	}
	want := map[string]any{"from": "App <app@example.com>", "to": []any{"ada@example.com"}, "subject": "Message 2", "text": "second"}
	if !reflect.DeepEqual(normalize(t, got[1]), want) {
		t.Fatalf("got %v, want %v", got[1], want)
	}
	b, err := os.ReadFile(filepath.Join(fx.dir, "mail.json"))
	if err != nil {
		t.Fatal(err)
	}
	var state data
	if err := json.Unmarshal(b, &state); err != nil {
		t.Fatal(err)
	}
	stored := state.Emails["00000000-0000-4000-8000-000000000002"]
	if state.Counter != 2 || stored["subject"] != "Message 2" || stored["created_at"] != "2026-01-05T09:00:00Z" {
		t.Fatalf("state: %s", b)
	}
}

func TestCounterContinuesFromState(t *testing.T) {
	fx := start(t)
	send(t, fx, "first")
	fx.stop()
	rec, err := record.Create(filepath.Join(t.TempDir(), "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	f, err := NewSMTP(filepath.Join(fx.dir, "mail.json"), func() time.Time { return clock }, rec, record.NewActivity())
	if err != nil {
		t.Fatal(err)
	}
	host, port := f.Addr()
	c, _ := textproto.Dial("tcp", net.JoinHostPort(host, port))
	defer c.Close()
	c.ReadResponse(220)
	for _, line := range []string{"HELO x", "MAIL FROM:<a@example.com>", "RCPT TO:<b@example.com>"} {
		c.PrintfLine("%s", line)
		c.ReadResponse(250)
	}
	c.PrintfLine("DATA")
	c.ReadResponse(354)
	c.PrintfLine("Subject: again\r\n\r\nhi\r\n.")
	_, msg, err := c.ReadResponse(250)
	if err != nil || !strings.HasSuffix(msg, "00000000-0000-4000-8000-000000000002") {
		t.Fatalf("%v: %s", err, msg)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func send(t *testing.T, fx *fixture, body string) {
	t.Helper()
	c := fx.dial()
	fx.cmd(c, 250, "EHLO x")
	fx.cmd(c, 250, "MAIL FROM:<a@example.com>")
	fx.cmd(c, 250, "RCPT TO:<b@example.com>")
	fx.cmd(c, 354, "DATA")
	fx.cmd(c, 250, "Subject: s\r\n\r\n%s\r\n.", body)
	fx.cmd(c, 221, "QUIT")
}

func TestAuthAcceptsAnyCredentials(t *testing.T) {
	fx := start(t)
	c := fx.dial()
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	fx.cmd(c, 250, "EHLO x")
	if got := fx.cmd(c, 334, "AUTH LOGIN"); got != "VXNlcm5hbWU6" {
		t.Fatalf("challenge %q", got)
	}
	fx.cmd(c, 334, "%s", b64("user"))
	fx.cmd(c, 235, "%s", b64("wrong, but accepted"))
	fx.cmd(c, 334, "AUTH LOGIN %s", b64("user"))
	fx.cmd(c, 235, "%s", b64("pw"))
	fx.cmd(c, 334, "AUTH PLAIN")
	fx.cmd(c, 235, "%s", b64("\x00user\x00pw"))
	fx.cmd(c, 235, "AUTH PLAIN %s", b64("\x00user\x00pw"))
	fx.cmd(c, 504, "AUTH CRAM-MD5")
	fx.cmd(c, 334, "AUTH PLAIN")
	fx.cmd(c, 501, "*")
	fx.cmd(c, 221, "QUIT")
	for _, call := range fx.stop() {
		if strings.Contains(string(mustJSON(t, call)), b64("pw")) {
			t.Fatalf("credentials were recorded: %+v", call)
		}
	}
}

func mustJSON(t *testing.T, v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestProtocolErrors(t *testing.T) {
	fx := start(t)
	c := fx.dial()
	fx.cmd(c, 250, "EHLO x")
	fx.cmd(c, 503, "RCPT TO:<b@example.com>")
	fx.cmd(c, 503, "DATA")
	fx.cmd(c, 501, "MAIL TO:<a@example.com>")
	fx.cmd(c, 250, "RSET")
	fx.cmd(c, 552, "MAIL FROM:<a@example.com> SIZE=99999999999")
	fx.cmd(c, 250, "MAIL FROM:<a@example.com> BODY=8BITMIME")
	fx.cmd(c, 503, "MAIL FROM:<a@example.com>")
	fx.cmd(c, 554, "DATA")
	fx.cmd(c, 250, "RSET")
	fx.cmd(c, 500, "XYZZY")
	fx.cmd(c, 250, "MAIL FROM:<>")
	fx.cmd(c, 250, "RCPT TO:<b@example.com>")
	fx.cmd(c, 354, "DATA")
	big := strings.Repeat(strings.Repeat("x", 998)+"\r\n", MaxMessage/998+10)
	c.W.WriteString(big + ".\r\n")
	c.W.Flush()
	fx.expect(c, 552)
	fx.cmd(c, 221, "QUIT")
	var got []string
	for _, call := range fx.stop() {
		got = append(got, call.Path+" "+itoa(call.Status))
	}
	want := "RCPT 503,DATA 503,MAIL 501,MAIL 552,MAIL 503,DATA 554,XYZZY 500,DATA 552"
	if strings.Join(got, ",") != want {
		t.Fatalf("recorded %v, want %s", got, want)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestNonSMTPConnectionIsAStray(t *testing.T) {
	fx := start(t)
	c := fx.dial()
	c.PrintfLine("GET / HTTP/1.1")
	c.PrintfLine("Host: localhost")
	c.PrintfLine("")
	if _, _, err := c.ReadResponse(500); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ReadLine(); err == nil {
		t.Fatal("the session stayed open")
	}
	quiet, err := net.Dial("tcp", fx.addr)
	if err != nil {
		t.Fatal(err)
	}
	quiet.Close()
	if !fx.act.WaitIdle(5 * time.Second) {
		t.Fatal("probes kept the fakes busy")
	}
	strays := fx.rec.Strays()
	if calls := fx.stop(); len(calls) != 0 || strays != 1 {
		t.Fatalf("calls %v, strays %d", calls, strays)
	}
}

func TestActivityCoversAMessageInFlight(t *testing.T) {
	fx := start(t)
	c := fx.dial()
	if fx.act.WaitIdle(50 * time.Millisecond) {
		t.Fatal("idle while a client is connected and hasn't sent its message")
	}
	fx.cmd(c, 250, "EHLO x")
	fx.cmd(c, 250, "MAIL FROM:<a@example.com>")
	fx.cmd(c, 250, "RCPT TO:<b@example.com>")
	fx.cmd(c, 354, "DATA")
	if fx.act.WaitIdle(50 * time.Millisecond) {
		t.Fatal("idle in the middle of DATA")
	}
	fx.cmd(c, 250, "Subject: s\r\n\r\nbody\r\n.")
	if !fx.act.WaitIdle(time.Second) {
		t.Fatal("still busy after the message, on an open connection")
	}
	fx.cmd(c, 250, "MAIL FROM:<a@example.com>")
	if fx.act.WaitIdle(50 * time.Millisecond) {
		t.Fatal("idle during a second transaction")
	}
	fx.cmd(c, 250, "RSET")
	if !fx.act.WaitIdle(time.Second) {
		t.Fatal("still busy after RSET")
	}
}

func TestParseMessage(t *testing.T) {
	raw := strings.Join([]string{
		`From: =?UTF-8?Q?Caf=C3=A9_Booking?= <bookings@example.com>`,
		`To: "Lovelace, Ada" <ada@example.com>, bob@example.com`,
		`Cc: Carol <carol@example.com>`,
		`Reply-To: support@example.com`,
		`Subject: =?UTF-8?B?Qm9va2luZyBjb25maXJtZWQg4pyU?=`,
		`Message-ID: <1@example.com>`,
		`Date: Mon, 05 Jan 2026 09:00:00 +0000`,
		`X-Tag: one`,
		`X-Tag: two`,
		`MIME-Version: 1.0`,
		`Content-Type: multipart/mixed; boundary="mixed"`,
		``,
		`--mixed`,
		`Content-Type: multipart/alternative; boundary="alt"`,
		``,
		`--alt`,
		`Content-Type: text/plain; charset=utf-8`,
		`Content-Transfer-Encoding: quoted-printable`,
		``,
		`Your booking is confirmed =E2=80=94 see you soon. A long line that wraps with=`,
		` a soft break.`,
		`Second line.`,
		`--alt`,
		`Content-Type: text/html; charset=utf-8`,
		`Content-Transfer-Encoding: base64`,
		``,
		base64.StdEncoding.EncodeToString([]byte("<p>Confirmed</p>")),
		`--alt--`,
		`--mixed`,
		`Content-Type: application/pdf; name="ignored.pdf"`,
		`Content-Disposition: attachment; filename*=UTF-8''re%C3%A7u.pdf`,
		`Content-Transfer-Encoding: base64`,
		``,
		base64.StdEncoding.EncodeToString([]byte("%PDF-1.4 fake")),
		`--mixed`,
		`Content-Type: image/png`,
		`Content-Disposition: inline; filename="=?UTF-8?Q?logo=C3=A9.png?="`,
		`Content-ID: <logo@booking>`,
		`Content-Transfer-Encoding: base64`,
		``,
		base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G'}),
		`--mixed`,
		`Content-Type: text/plain; charset=iso-8859-1`,
		`Content-Disposition: attachment; filename="notes.txt"`,
		``,
		"caf\xe9",
		`--mixed--`,
		``,
	}, "\r\n")
	email, sent := mailmsg.Parse([]byte(raw), []string{"ada@example.com", "BOB@example.com", "carol@example.com", "secret@example.com"})
	if !reflect.DeepEqual(sent, map[string]string{"Date": "Mon, 05 Jan 2026 09:00:00 +0000", "Message-Id": "<1@example.com>"}) {
		t.Fatalf("sent %v", sent)
	}
	got := normalize(t, email)
	want := normalize(t, map[string]any{
		"from":     "Café Booking <bookings@example.com>",
		"to":       []string{`"Lovelace, Ada" <ada@example.com>`, "bob@example.com"},
		"cc":       []string{"Carol <carol@example.com>"},
		"bcc":      []string{"secret@example.com"},
		"reply_to": []string{"support@example.com"},
		"subject":  "Booking confirmed ✔",
		"text":     "Your booking is confirmed — see you soon. A long line that wraps with a soft break.\nSecond line.",
		"html":     "<p>Confirmed</p>",
		"headers":  map[string]any{"X-Tag": []string{"one", "two"}},
		"attachments": []map[string]any{
			{"filename": "reçu.pdf", "content_type": "application/pdf", "size": 13, "sha256": mailmsg.Digest([]byte("%PDF-1.4 fake"))},
			{"filename": "logoé.png", "content_type": "image/png", "size": 4, "sha256": mailmsg.Digest([]byte{0x89, 'P', 'N', 'G'}), "content_id": "logo@booking", "inline": true},
			{"filename": "notes.txt", "content_type": "text/plain", "size": 4, "sha256": mailmsg.Digest([]byte("caf\xe9"))},
		},
	})
	if !reflect.DeepEqual(got, want) {
		g, _ := json.MarshalIndent(got, "", " ")
		w, _ := json.MarshalIndent(want, "", " ")
		t.Fatalf("got\n%s\nwant\n%s", g, w)
	}
}

func TestParsePlainMessage(t *testing.T) {
	raw := "From: a@example.com\nTo: b@example.com\nContent-Type: text/plain; charset=ISO-8859-1\nContent-Transfer-Encoding: 8bit\n\nol\xe9\r\nline two\n"
	email, _ := mailmsg.Parse([]byte(raw), []string{"b@example.com"})
	got := normalize(t, email)
	want := normalize(t, map[string]any{"from": "a@example.com", "to": []string{"b@example.com"}, "subject": nil, "text": "olé\nline two"})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestParseMalformedMessage(t *testing.T) {
	got, _ := mailmsg.Parse([]byte("no headers here"), []string{"b@example.com"})
	if got["sha256"] != mailmsg.Digest([]byte("no headers here")) || got["malformed"] == nil || got["subject"] != nil {
		t.Fatalf("got %v", got)
	}
}

func TestFakeAssignsMessageIDs(t *testing.T) {
	fx := start(t)
	message := func(c *textproto.Conn, headers string) {
		fx.cmd(c, 250, "MAIL FROM:<a@example.com>")
		fx.cmd(c, 250, "RCPT TO:<b@example.com>")
		fx.cmd(c, 354, "DATA")
		fx.cmd(c, 250, "%sSubject: s\r\n\r\nbody\r\n.", headers)
	}
	c := fx.dial()
	fx.cmd(c, 250, "EHLO x")
	message(c, "Message-ID: <12.4242.99@host.local>\r\nDate: Mon, 05 Jan 2026 09:00:00 +0000\r\n")
	message(c, "In-Reply-To: <12.4242.99@host.local>\r\nReferences: <inbound@elsewhere> <12.4242.99@host.local>\r\n")
	fx.rec.Add(record.Call{Service: "app", Kind: record.Response, Method: "GET", Path: "/sent", Response: map[string]any{"id": "12.4242.99@host.local"}})
	fx.cmd(c, 221, "QUIT")
	calls := fx.stop()
	got := sent(calls)
	if len(got) != 2 {
		t.Fatalf("sent %v", got)
	}
	if h, ok := got[0]["headers"]; ok {
		t.Fatalf("Message-ID and Date aren't part of the diffed email: %v", h)
	}
	want := map[string]any{"In-Reply-To": "<1@doppel-fake-smtp>", "References": "<inbound@elsewhere> <1@doppel-fake-smtp>"}
	if !reflect.DeepEqual(got[1]["headers"], want) {
		t.Fatalf("reply headers %v, want %v", got[1]["headers"], want)
	}
	if echo := calls[2].Response.(map[string]any)["id"]; echo != "1@doppel-fake-smtp" {
		t.Fatalf("a later recording echoing the client's id: %v", echo)
	}
	b, err := os.ReadFile(filepath.Join(fx.dir, "mail.json"))
	if err != nil {
		t.Fatal(err)
	}
	var state data
	if err := json.Unmarshal(b, &state); err != nil {
		t.Fatal(err)
	}
	first := state.Emails["00000000-0000-4000-8000-000000000001"]
	if first["message_id"] != "<1@doppel-fake-smtp>" || first["sent_headers"].(map[string]any)["Message-Id"] != "<12.4242.99@host.local>" {
		t.Fatalf("state: %s", b)
	}
	if second := state.Emails["00000000-0000-4000-8000-000000000002"]; second["message_id"] != "<2@doppel-fake-smtp>" || second["sent_headers"] != nil {
		t.Fatalf("a message without a Message-ID still gets the fake's, and no client headers: %s", b)
	}

	dir2 := t.TempDir()
	rec, err := record.Create(filepath.Join(dir2, "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	f, err := NewSMTP(filepath.Join(fx.dir, "mail.json"), func() time.Time { return clock }, rec, record.NewActivity())
	if err != nil {
		t.Fatal(err)
	}
	fx2 := &fixture{t: t, dir: dir2, rec: rec, act: record.NewActivity(), fake: f}
	host, port := f.Addr()
	fx2.addr = net.JoinHostPort(host, port)
	c2 := fx2.dial()
	fx2.cmd(c2, 250, "EHLO x")
	fx2.cmd(c2, 250, "MAIL FROM:<a@example.com>")
	fx2.cmd(c2, 250, "RCPT TO:<b@example.com>")
	fx2.cmd(c2, 354, "DATA")
	fx2.cmd(c2, 250, "In-Reply-To: <12.4242.99@host.local>\r\nSubject: s\r\n\r\nbody\r\n.")
	fx2.cmd(c2, 221, "QUIT")
	if h := sent(fx2.stop())[0]["headers"].(map[string]any); h["In-Reply-To"] != "<1@doppel-fake-smtp>" {
		t.Fatalf("after a restart: %v", h)
	}
}

func TestSMTPEnvelopeDecidesWhoGetsTheMail(t *testing.T) {
	fx := start(t)
	c := fx.dial()
	fx.cmd(c, 250, "EHLO x")
	for _, rcpts := range [][]string{{"ann@example.com", "bob@example.com"}, {"ann@example.com"}, {"ann@example.com", "bob@example.com", "audit@example.com"}} {
		fx.cmd(c, 250, "MAIL FROM:<shop@example.com>")
		for _, r := range rcpts {
			fx.cmd(c, 250, "RCPT TO:<%s>", r)
		}
		fx.cmd(c, 354, "DATA")
		fx.cmd(c, 250, "From: shop@example.com\r\nTo: ann@example.com, bob@example.com\r\nSubject: Hi\r\n\r\nx\r\n.")
	}
	fx.cmd(c, 221, "QUIT")
	to := []string{"ann@example.com", "bob@example.com"}
	want := normalize(t, []map[string]any{
		{"from": "shop@example.com", "to": to, "subject": "Hi", "text": "x"},
		{"from": "shop@example.com", "to": to, "not_sent_to": []string{"bob@example.com"}, "subject": "Hi", "text": "x"},
		{"from": "shop@example.com", "to": to, "bcc": []string{"audit@example.com"}, "subject": "Hi", "text": "x"},
	})
	if got := normalize(t, sent(fx.stop())); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
