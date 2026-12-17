package mailmsg_test

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/mail"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailgun"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/postmark"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/sendgrid"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/ses"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestSixProvidersSendTheSameEmail(t *testing.T) {
	type obj = map[string]any
	type list = []any
	want := obj{"from": "Booking <bookings@example.com>", "to": list{"Ada <ada@example.com>"},
		"cc": list{"carol@example.com"}, "bcc": list{"audit@example.com"}, "reply_to": list{"support@example.com"},
		"subject": "Booking confirmed", "text": "See you", "headers": obj{"X-Booking": "42"}}
	for _, provider := range []string{"resend", "smtp", "mailgun", "sendgrid", "postmark", "ses"} {
		t.Run(provider, func(t *testing.T) {
			dir := t.TempDir()
			callsFile := filepath.Join(dir, "calls.jsonl")
			rec, err := record.Create(callsFile)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { rec.Close() })
			act := record.NewActivity()
			clock := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
			stateFile := filepath.Join(dir, "state.json")
			var handler interface {
				http.Handler
				Close() error
			}
			var path string
			var body any
			headers := map[string]string{"Content-Type": "application/json"}
			switch provider {
			case "smtp":
				s, err := mail.NewSMTP(stateFile, func() time.Time { return clock }, rec, act)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { s.Close() })
				host, port := s.Addr()
				msg := "From: Booking <bookings@example.com>\r\nTo: Ada <ada@example.com>\r\nCc: carol@example.com\r\nReply-To: support@example.com\r\nSubject: Booking confirmed\r\nX-Booking: 42\r\nMessage-ID: <client@random>\r\nDate: Mon, 05 Jan 2026 09:00:00 +0000\r\n\r\nSee you\r\n"
				if err := smtp.SendMail(net.JoinHostPort(host, port), nil, "bookings@example.com", []string{"ada@example.com", "carol@example.com", "audit@example.com"}, []byte(msg)); err != nil {
					t.Fatal(err)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
			case "resend":
				handler, err = mail.New(stateFile, func() time.Time { return clock }, rec, act)
				path, body = "/emails", want
				headers["Authorization"] = "Bearer key"
			case "mailgun":
				handler, err = mailgun.New(stateFile, func() time.Time { return clock }, rec, act)
				path = "/v3/mg.example.com/messages"
				body = url.Values{"from": {want["from"].(string)}, "to": {"Ada <ada@example.com>"}, "cc": {"carol@example.com"}, "bcc": {"audit@example.com"}, "h:Reply-To": {"support@example.com"}, "subject": {"Booking confirmed"}, "text": {"See you"}, "h:X-Booking": {"42"}, "h:Message-Id": {"<client@random>"}, "h:Date": {"Mon, 05 Jan 2026 09:00:00 +0000"}}
				headers["Content-Type"] = "application/x-www-form-urlencoded"
				headers["Authorization"] = "Basic YXBpOmtleQ=="
			case "sendgrid":
				handler, err = sendgrid.New(stateFile, func() time.Time { return clock }, rec, act)
				path, body = "/v3/mail/send", obj{"from": obj{"email": "bookings@example.com", "name": "Booking"}, "reply_to": obj{"email": "support@example.com"}, "subject": "Booking confirmed", "content": list{obj{"type": "text/plain", "value": "See you"}}, "headers": obj{"X-Booking": "42", "message-ID": "<client@random>", "DATE": "client date"}, "personalizations": list{obj{"to": list{obj{"email": "ada@example.com", "name": "Ada"}}, "cc": list{obj{"email": "carol@example.com"}}, "bcc": list{obj{"email": "audit@example.com"}}}}}
				headers["Authorization"] = "Bearer key"
			case "postmark":
				handler, err = postmark.New(stateFile, func() time.Time { return clock }, rec, act)
				path, body = "/email", obj{"From": want["from"], "To": "Ada <ada@example.com>", "Cc": "carol@example.com", "Bcc": "audit@example.com", "ReplyTo": "support@example.com", "Subject": "Booking confirmed", "TextBody": "See you", "Headers": list{obj{"Name": "X-Booking", "Value": "42"}, obj{"Name": "message-ID", "Value": "<client@random>"}, obj{"Name": "DATE", "Value": "client date"}}}
				headers["X-Postmark-Server-Token"] = "key"
			case "ses":
				handler, err = ses.New(stateFile, func() time.Time { return clock }, rec, act)
				path, body = "/v2/email/outbound-emails", obj{"FromEmailAddress": want["from"], "Destination": obj{"ToAddresses": list{"Ada <ada@example.com>"}, "CcAddresses": list{"carol@example.com"}, "BccAddresses": list{"audit@example.com"}}, "ReplyToAddresses": list{"support@example.com"}, "Content": obj{"Simple": obj{"Subject": obj{"Data": "Booking confirmed"}, "Body": obj{"Text": obj{"Data": "See you"}}, "Headers": list{obj{"Name": "X-Booking", "Value": "42"}, obj{"Name": "message-ID", "Value": "<client@random>"}, obj{"Name": "DATE", "Value": "client date"}}}}}
				headers["Authorization"] = "AWS4-HMAC-SHA256 Credential=key, Signature=0"
			}
			if err != nil {
				t.Fatal(err)
			}
			if handler != nil {
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				if form, ok := body.(url.Values); ok {
					raw = []byte(form.Encode())
				}
				r := httptest.NewRequest("POST", "http://fake"+path, bytes.NewReader(raw))
				for k, v := range headers {
					r.Header.Set(k, v)
				}
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				if w.Code < 200 || w.Code >= 300 {
					t.Fatalf("%d %s", w.Code, w.Body)
				}
				if err := handler.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if err := rec.Close(); err != nil {
				t.Fatal(err)
			}
			calls, err := record.Load(callsFile)
			if err != nil {
				t.Fatal(err)
			}
			var entries []map[string]any
			for _, call := range calls {
				if section, items, ok := fakes.Entries(call); ok && section == "emails" {
					entries = append(entries, items...)
				}
			}
			gotJSON, _ := json.Marshal(entries)
			wantJSON, _ := json.Marshal([]obj{want})
			if !bytes.Equal(gotJSON, wantJSON) {
				t.Fatalf("got %s\nwant %s", gotJSON, wantJSON)
			}
		})
	}
}
