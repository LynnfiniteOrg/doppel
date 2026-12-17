package mailmsg

import (
	"strings"
	"testing"
	"time"
)

var clock = time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)

func TestBuildRoundTrip(t *testing.T) {
	in, err := DecodeInbound([]byte(`{"from": "Zoë <zoe@example.com>", "to": ["Desk <reply+AbC123@desk.example.com>"],
		"reply_to": "zoe.home@example.com", "subject": "Re: Ticket #42 — dates", "text": "Fine by me.\nZoë", "html": "<p>Fine</p>",
		"in_reply_to": "<t42@desk.example.com>", "headers": {"X-Priority": "1"},
		"attachments": [{"filename": "ok.txt", "content_type": "text/plain", "content": "ok"}, {"filename": "i.png", "content_type": "image/png", "content_base64": "AAEC", "content_id": "i1", "inline": true}]}`), "Test", "")
	if err != nil {
		t.Fatal(err)
	}
	b := in.Build(clock, "<doppel-inbound-1@example.com>")
	email, sent := Parse(b.Raw, nil)
	if email["from"] != "Zoë <zoe@example.com>" || email["subject"] != "Re: Ticket #42 — dates" || email["text"] != "Fine by me.\nZoë" || email["html"] != "<p>Fine</p>" {
		t.Fatalf("parsed %v", email)
	}
	if to := email["to"].([]any); to[0] != "Desk <reply+AbC123@desk.example.com>" {
		t.Fatalf("to %v", to)
	}
	headers := email["headers"].(map[string]any)
	if headers["In-Reply-To"] != "<t42@desk.example.com>" || headers["References"] != "<t42@desk.example.com>" || headers["X-Priority"] != "1" {
		t.Fatalf("headers %v", headers)
	}
	if sent["Message-Id"] != "<doppel-inbound-1@example.com>" || sent["Date"] != "Mon, 5 Jan 2026 09:00:00 +0000" {
		t.Fatalf("sent %v", sent)
	}
	atts := email["attachments"].([]any)
	if len(atts) != 2 || atts[0].(map[string]any)["sha256"] != Digest([]byte("ok")) || atts[1].(map[string]any)["content_id"] != "i1" {
		t.Fatalf("attachments %v", atts)
	}
	if in.EnvelopeRecipient() != "reply+AbC123@desk.example.com" || in.EnvelopeSender() != "zoe@example.com" {
		t.Fatalf("envelope %s %s", in.EnvelopeRecipient(), in.EnvelopeSender())
	}
	if b2 := in.Build(clock, "<doppel-inbound-1@example.com>"); string(b2.Raw) != string(b.Raw) {
		t.Fatal("the same email built twice differs")
	}
}

func TestDecodeInboundRefuses(t *testing.T) {
	for body, want := range map[string]string{
		`[]`: "JSON object",
		`{"from": "a@x.com", "to": "b@x.com", "bogus": 1}`:                                                        `"bogus"`,
		`{"from": "a@x.com"}`:                                                                                     "to is required",
		`{"from": "a@x.com", "to": "b@x.com", "subject": "a\r\nBcc: c@x.com"}`:                                    "one line",
		`{"from": "a@x.com", "to": "b@x.com", "headers": {"Content-Type": "x"}}`:                                  "written by the fake",
		`{"from": "a@x.com", "to": "b@x.com", "recipient": "B <b@x.com>"}`:                                        "bare address",
		`{"from": "a@x.com", "to": "b@x.com", "date": "yesterday"}`:                                               "RFC 5322",
		`{"from": "a@x.com", "to": "b@x.com", "attachments": [{"filename": "a"}]}`:                                "exactly one",
		`{"from": "a@x.com", "to": "b@x.com", "attachments": [{"filename": "a", "content": "", "inline": true}]}`: "content_id",
		`{"from": "a@x.com", "to": "b@x.com", "attachments": [{"file": "a.txt"}]}`:                                "doppel.json",
	} {
		if _, err := DecodeInbound([]byte(body), "Test", ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want an error with %s", body, err, want)
		}
	}
}
