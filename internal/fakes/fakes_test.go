package fakes

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/sms"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/stripe"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestWebhooksFromEveryFakeShareOneQueue(t *testing.T) {
	var running atomic.Int32
	var mu sync.Mutex
	var seen []string
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if running.Add(1) != 1 {
			t.Error("two webhooks were in flight at once")
		}
		defer running.Add(-1)
		time.Sleep(5 * time.Millisecond)
		b, _ := io.ReadAll(r.Body)
		if strings.HasPrefix(r.URL.Path, "/webhooks/stripe") {
			event := "stripe"
			if i := strings.Index(string(b), `"type":"`); i >= 0 {
				event += ":" + strings.SplitN(string(b)[i+8:], `"`, 2)[0]
			}
			mu.Lock()
			seen = append(seen, event)
			mu.Unlock()
		} else {
			form, _ := url.ParseQuery(string(b))
			mu.Lock()
			seen = append(seen, "sms:"+form.Get("MessageStatus"))
			mu.Unlock()
		}
	}))
	defer app.Close()

	rec, err := record.Create(filepath.Join(t.TempDir(), "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	act := record.NewActivity()
	set, err := Start(Configs{
		"stripe": &stripe.Config{WebhookPath: "/webhooks/stripe"},
		"sms":    &sms.Config{Provider: "twilio"},
	}, filepath.Join(t.TempDir(), "fakes"), time.Now, rec, act, record.NewGate(), false)
	if err != nil {
		t.Fatal(err)
	}
	set.SetApp(app.URL, nil)
	env := set.Env()
	if env["DOPPEL_FAKE_SMS_URL"] == "" || env["DOPPEL_FAKE_SMS_AUTH_TOKEN"] == "" {
		t.Fatalf("env: %v", env)
	}

	post := func(base, path, form string) {
		t.Helper()
		r, _ := http.NewRequest("POST", base+path, strings.NewReader(form))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.SetBasicAuth("AC00000000000000000000000000000001", "token")
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			t.Fatalf("%s: %d", path, resp.StatusCode)
		}
	}
	text := "To=%2B12025550142&From=%2B15005550006&Body=x&StatusCallback=" + url.QueryEscape("https://app.example.test/webhooks/twilio")
	pay := "amount=500&currency=usd&confirm=true&payment_method=pm_card_visa"
	sms, stripe := env["DOPPEL_FAKE_SMS_URL"], env["DOPPEL_FAKE_STRIPE_URL"]
	post(sms, "/2010-04-01/Accounts/AC00000000000000000000000000000001/Messages.json", text)
	post(stripe, "/v1/payment_intents", pay)
	post(sms, "/2010-04-01/Accounts/AC00000000000000000000000000000001/Messages.json", text)
	if err := set.Close(); err != nil {
		t.Fatal(err)
	}
	want := "sms:sent sms:delivered stripe:payment_intent.succeeded sms:sent sms:delivered"
	if got := strings.Join(seen, " "); got != want {
		t.Fatalf("webhooks arrived as\n%s\nwant\n%s", got, want)
	}
}
