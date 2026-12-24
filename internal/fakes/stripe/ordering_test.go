package stripe

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type slowWriter struct {
	http.ResponseWriter
	delay time.Duration
}

func (w slowWriter) WriteHeader(status int) {
	time.Sleep(w.delay)
	w.ResponseWriter.WriteHeader(status)
}

type orderingRig struct {
	t     *testing.T
	f     *Fake
	srv   *httptest.Server
	rec   *record.Recorder
	path  string
	hooks *webhook.Queue
}

func newOrderingRig(t *testing.T, slowFirst time.Duration, slowPages time.Duration) *orderingRig {
	t.Helper()
	first := true
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if first {
			first = false
			time.Sleep(slowFirst)
		}
	}))
	t.Cleanup(app.Close)
	path := filepath.Join(t.TempDir(), "calls.jsonl")
	rec, err := record.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	act := record.NewActivity()
	hooks := webhook.New(act, record.NewGate())
	f, err := New(filepath.Join(t.TempDir(), "stripe.json"), func() time.Time { return clock }, rec, act, hooks)
	if err != nil {
		t.Fatal(err)
	}
	f.SetWebhookURL(app.URL+"/webhooks/stripe", nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := hostedPage(r.URL.Path); ok {
			w = slowWriter{w, slowPages}
		}
		f.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	f.SetBaseURL(srv.URL)
	return &orderingRig{t: t, f: f, srv: srv, rec: rec, path: path, hooks: hooks}
}

func (o *orderingRig) api(path string, params url.Values) map[string]any {
	o.t.Helper()
	req, _ := http.NewRequest("POST", o.srv.URL+path, strings.NewReader(params.Encode()))
	req.Header.Set("Authorization", "Bearer sk_test_doppel")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		o.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != 200 {
		o.t.Fatalf("%s: %d %v", path, resp.StatusCode, out)
	}
	return out
}

func (o *orderingRig) visit(link string) int {
	o.t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(link)
	if err != nil {
		o.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func (o *orderingRig) calls() []string {
	o.t.Helper()
	o.srv.Close()
	o.hooks.Close()
	o.rec.Close()
	calls, err := record.Load(o.path)
	if err != nil {
		o.t.Fatal(err)
	}
	var out []string
	for _, c := range calls {
		if c.Kind == record.Webhook {
			out = append(out, "webhook "+c.Request.(map[string]any)["type"].(string))
		} else {
			out = append(out, c.Method+" "+c.Path)
		}
	}
	return out
}

func TestHostedCheckoutIsOrderedWithWebhooks(t *testing.T) {
	for _, c := range []struct {
		name              string
		slowApp, slowPage time.Duration
	}{
		{"earlier webhook still in delivery", 400 * time.Millisecond, 0},
		{"page slow to be recorded", 0, 300 * time.Millisecond},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := newOrderingRig(t, c.slowApp, c.slowPage)
			o.api("/v1/payment_intents", url.Values{"amount": {"500"}, "currency": {"usd"}, "payment_method": {"pm_card_visa"}, "confirm": {"true"}, "return_url": {"http://x"}})
			if c.slowApp == 0 {
				o.f.act.WaitIdle(5 * time.Second)
			}
			s := o.api("/v1/checkout/sessions", url.Values{"mode": {"payment"}, "success_url": {"http://app.test/ok"},
				"line_items[0][quantity]": {"1"}, "line_items[0][price_data][currency]": {"usd"},
				"line_items[0][price_data][unit_amount]": {"700"}, "line_items[0][price_data][product_data][name]": {"Seat"}})
			if status := o.visit(s["url"].(string)); status != http.StatusSeeOther {
				t.Fatalf("visit: %d", status)
			}
			got := o.calls()
			want := []string{
				"POST /v1/payment_intents",
				"POST /v1/checkout/sessions",
				"webhook payment_intent.succeeded",
				"GET /checkout/" + s["id"].(string),
				"webhook payment_intent.succeeded",
				"webhook checkout.session.completed",
			}
			if c.slowApp == 0 {
				want[1], want[2] = want[2], want[1]
			}
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Fatalf("recorded\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
			}
		})
	}
}

func TestAPIWebhookRecordedAfterRequest(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
	}))
	defer app.Close()
	path := filepath.Join(t.TempDir(), "calls.jsonl")
	rec, err := record.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	act := record.NewActivity()
	hooks := webhook.New(act, record.NewGate())
	f, err := New(filepath.Join(t.TempDir(), "stripe.json"), func() time.Time { return clock }, rec, act, hooks)
	if err != nil {
		t.Fatal(err)
	}
	f.SetWebhookURL(app.URL+"/webhooks/stripe", nil)
	r := httptest.NewRequest("POST", "http://fake/v1/payment_intents", strings.NewReader("amount=500&currency=usd&payment_method=pm_card_visa&confirm=true&return_url=http://x"))
	r.Header.Set("Authorization", "Bearer sk_test_doppel")
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	f.ServeHTTP(slowWriter{w, 50 * time.Millisecond}, r)
	if w.Code != 200 {
		t.Fatalf("payment_intent: %d %s", w.Code, w.Body)
	}
	hooks.Close()
	rec.Close()
	calls, err := record.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0].Kind != record.Request || calls[1].Kind != record.Webhook {
		t.Fatalf("recorded: %+v", calls)
	}
}
