package fakes

import (
	"fmt"
	"io"
	"net/http"
	"net/smtp"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/mail"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailgun"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/postmark"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/sendgrid"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/ses"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/slack"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/sms"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhooks"
	"github.com/LynnfiniteOrg/doppel/internal/inbox"
	"github.com/LynnfiniteOrg/doppel/internal/outbound"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestInboxCapturesAllMailersSMSSlackAndWebhooks(t *testing.T) {
	rec, err := record.Create(filepath.Join(t.TempDir(), "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	in := NewInbox(rec)
	clock := func() time.Time { return time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC) }

	smtpSet, err := Start(Configs{
		"mail": &mail.Config{Provider: "smtp"},
	}, filepath.Join(t.TempDir(), "smtp"), clock, rec, record.NewActivity(), record.NewGate(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer smtpSet.Close()

	smtpAddr := smtpSet.Env()["DOPPEL_FAKE_SMTP_HOST"] + ":" + smtpSet.Env()["DOPPEL_FAKE_SMTP_PORT"]
	smtpMsg := "From: Ghost <noreply@ghost.test>\r\nTo: Alice <alice@example.test>\r\nSubject: Sign in link\r\nContent-Type: text/plain\r\n\r\nhttps://ghost.test/magic?token=smtp1\r\n"
	if err := smtp.SendMail(smtpAddr, nil, "noreply@ghost.test", []string{"alice@example.test"}, []byte(smtpMsg)); err != nil {
		t.Fatal(err)
	}

	cfgs := Configs{
		"mail":     &mail.Config{Provider: "resend"},
		"mailgun":  &mailgun.Config{},
		"sendgrid": &sendgrid.Config{},
		"postmark": &postmark.Config{},
		"ses":      &ses.Config{},
		"sms":      &sms.Config{Provider: "twilio", VerifyCode: "654321", VerifyServices: map[string]string{"VA00000000000000000000000000000001": "App"}},
		"webhooks": &webhooks.Config{
			Responses: []webhooks.Response{
				{Path: "/flaky", Status: 503, Times: 1},
			},
		},
		"slack":    &slack.Config{},
	}
	if err := cfgs.Check(); err != nil {
		t.Fatal(err)
	}
	set, err := Start(cfgs, filepath.Join(t.TempDir(), "fakes"), clock, rec, record.NewActivity(), record.NewGate(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()

	out, err := outbound.Start(rec)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	for _, r := range set.Routes() {
		out.Route(r[0], r[1])
	}
	for _, a := range set.Addresses() {
		rec.Normalize(a[0], a[1])
	}
	proxyURL, _ := url.Parse(out.Env()["HTTP_PROXY"])
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}

	do := func(method, target, ctype, body string, header map[string]string, auth ...string) {
		t.Helper()
		req, err := http.NewRequest(method, target, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		for k, v := range header {
			req.Header.Set(k, v)
		}
		if len(auth) == 2 {
			req.SetBasicAuth(auth[0], auth[1])
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		respBody, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			t.Fatalf("%s %s -> %d: %s", method, target, resp.StatusCode, respBody)
		}
	}

	env := set.Env()
	rec.Normalize("http://127.0.0.1:54321/_doppel/tok123", "doppel-app")
	rec.Normalize("127.0.0.1:54321/_doppel/tok123", "doppel-app")

	do("POST", env["DOPPEL_FAKE_MAIL_URL"]+"/emails", "application/json",
		`{"from":"noreply@example.test","to":"bob@example.test","subject":"Resend Link","text":"http://127.0.0.1:54321/_doppel/tok123/verify?code=resend-tok"}`,
		map[string]string{"Authorization": "Bearer re_doppel"})

	mgBatch := url.Values{
		"from":                {"news@example.test"},
		"to":                  {"c1@example.test", "c2@example.test"},
		"subject":             {"Hi %recipient.name%"},
		"text":                {"Code %recipient.code%"},
		"recipient-variables": {`{"c1@example.test":{"name":"One","code":"111"},"c2@example.test":{"name":"Two","code":"222"}}`},
	}.Encode()
	do("POST", env["DOPPEL_FAKE_MAILGUN_URL"]+"/v3/mg.example.test/messages", "application/x-www-form-urlencoded", mgBatch, nil, "api", "key-doppel")

	do("POST", env["DOPPEL_FAKE_SENDGRID_URL"]+"/v3/mail/send", "application/json",
		`{"personalizations":[{"to":[{"email":"sg@example.test"}]}],"from":{"email":"noreply@example.test"},"subject":"SendGrid Welcome","content":[{"type":"text/plain","value":"sg-tok"}]}`,
		map[string]string{"Authorization": "Bearer SG.doppel"})

	do("POST", env["DOPPEL_FAKE_POSTMARK_URL"]+"/email", "application/json",
		`{"From":"noreply@example.test","To":"pm@example.test","Subject":"Postmark Reset","TextBody":"pm-tok"}`,
		map[string]string{"X-Postmark-Server-Token": "pm-doppel"})

	awsHeaders := map[string]string{
		"Authorization": "AWS4-HMAC-SHA256 Credential=AKIDOPPEL/20260105/us-east-1/ses/aws4_request, SignedHeaders=host, Signature=00",
	}
	do("POST", env["DOPPEL_FAKE_SES_URL"]+"/v2/email/outbound-emails", "application/json",
		`{"FromEmailAddress":"noreply@example.test","Destination":{"ToAddresses":["ses2@example.test"]},"Content":{"Simple":{"Subject":{"Data":"SES v2"},"Body":{"Text":{"Data":"ses2-tok"}}}}}`,
		awsHeaders)
	sesV1 := url.Values{
		"Action":                           {"SendEmail"},
		"Version":                          {"2010-12-01"},
		"Source":                           {"noreply@example.test"},
		"Destination.ToAddresses.member.1": {"ses1@example.test"},
		"Message.Subject.Data":             {"SES v1"},
		"Message.Body.Text.Data":           {"ses1-tok"},
	}.Encode()
	do("POST", env["DOPPEL_FAKE_SES_URL"]+"/", "application/x-www-form-urlencoded", sesV1, awsHeaders)

	do("POST", env["DOPPEL_FAKE_SMS_URL"]+"/2010-04-01/Accounts/AC00000000000000000000000000000001/Messages.json", "application/x-www-form-urlencoded",
		url.Values{"To": {"+12025550111"}, "From": {"+15005550006"}, "Body": {"SMS code 1234"}}.Encode(),
		nil, "AC00000000000000000000000000000001", "tok")
	do("POST", env["DOPPEL_FAKE_SMS_URL"]+"/v2/Services/VA00000000000000000000000000000001/Verifications", "application/x-www-form-urlencoded",
		url.Values{"To": {"+12025550222"}, "Channel": {"sms"}}.Encode(),
		nil, "AC00000000000000000000000000000001", "tok")

	failedReq, err := http.NewRequest("POST", env["DOPPEL_FAKE_WEBHOOKS_URL"]+"/flaky", strings.NewReader(`{"event":"order.paid","id":"ord_retry"}`))
	if err != nil {
		t.Fatal(err)
	}
	failedReq.Header.Set("Content-Type", "application/json")
	failedResp, err := client.Do(failedReq)
	if err != nil {
		t.Fatal(err)
	}
	failedResp.Body.Close()
	if failedResp.StatusCode != 503 {
		t.Fatalf("want 503 on first flaky delivery, got %d", failedResp.StatusCode)
	}
	if gotFailed, _ := in.List(inbox.Filter{Kind: inbox.KindWebhook, Event: "order.paid"}); len(gotFailed) != 0 {
		t.Fatalf("failed webhook delivery must not appear in inbox: %+v", gotFailed)
	}

	do("POST", env["DOPPEL_FAKE_WEBHOOKS_URL"]+"/orders", "application/json",
		`{"event":"order.paid","id":"ord_1"}`, nil)
	do("POST", env["DOPPEL_FAKE_SLACK_WEBHOOK_URL"], "application/json",
		`{"text":"Post published via webhook"}`, nil)
	do("POST", env["DOPPEL_FAKE_SLACK_API_URL"]+"chat.postMessage", "application/json",
		`{"channel":"#random","text":"Post published via API"}`,
		map[string]string{"Authorization": "Bearer " + env["DOPPEL_FAKE_SLACK_BOT_TOKEN"]})

	all, total := in.List(inbox.Filter{})
	if total != 13 || len(all) != 13 {
		t.Fatalf("total=%d len=%d entries=%+v", total, len(all), all)
	}

	checks := []struct {
		name   string
		filter inbox.Filter
		want   int
	}{
		{"smtp", inbox.Filter{Kind: inbox.KindEmail, Service: "mail", To: "alice@example.test", Text: "smtp1"}, 1},
		{"resend", inbox.Filter{Kind: inbox.KindEmail, Service: "mail", To: "bob@example.test", Text: "resend-tok"}, 1},
		{"mailgun_c1", inbox.Filter{Kind: inbox.KindEmail, Service: "mailgun", To: "c1@example.test", Subject: "One", Text: "111"}, 1},
		{"mailgun_c2", inbox.Filter{Kind: inbox.KindEmail, Service: "mailgun", To: "c2@example.test", Subject: "Two", Text: "222"}, 1},
		{"sendgrid", inbox.Filter{Kind: inbox.KindEmail, Service: "sendgrid", To: "sg@example.test", Text: "sg-tok"}, 1},
		{"postmark", inbox.Filter{Kind: inbox.KindEmail, Service: "postmark", To: "pm@example.test", Text: "pm-tok"}, 1},
		{"ses_v2", inbox.Filter{Kind: inbox.KindEmail, Service: "ses", To: "ses2@example.test", Text: "ses2-tok"}, 1},
		{"ses_v1", inbox.Filter{Kind: inbox.KindEmail, Service: "ses", To: "ses1@example.test", Text: "ses1-tok"}, 1},
		{"sms", inbox.Filter{Kind: inbox.KindSMS, To: "+12025550111", Text: "1234"}, 1},
		{"verify", inbox.Filter{Kind: inbox.KindSMS, To: "+12025550222", Channel: "sms", Text: "654321"}, 1},
		{"webhook", inbox.Filter{Kind: inbox.KindWebhook, Event: "order.paid", URL: "doppel-fake-webhooks/hooks/orders", Text: "ord_1"}, 1},
		{"slack_webhook", inbox.Filter{Kind: inbox.KindSlack, Channel: "general", Text: "via webhook"}, 1},
		{"slack_api", inbox.Filter{Kind: inbox.KindSlack, Channel: "#random", Text: "via API"}, 1},
	}
	for _, c := range checks {
		got, _ := in.List(c.filter)
		if len(got) != c.want {
			t.Errorf("%s: got %d (%+v), want %d", c.name, len(got), got, c.want)
		}
	}
	resendGot, _ := in.List(inbox.Filter{Kind: inbox.KindEmail, Service: "mail", To: "bob@example.test"})
	if len(resendGot) != 1 || resendGot[0].Item["text"] != "http://127.0.0.1:54321/_doppel/tok123/verify?code=resend-tok" {
		t.Fatalf("live inbox email must retain unnormalized URL: %+v", resendGot)
	}
	if fmt.Sprint(all[0].Index, all[12].Index) != "1 13" {
		t.Fatalf("unexpected indices: %d .. %d", all[0].Index, all[12].Index)
	}
}
