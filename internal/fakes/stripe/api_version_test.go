package stripe

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	stripego "github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"
)

type sdkApp struct {
	*httptest.Server
	mu       sync.Mutex
	secret   string
	versions []string
	refused  []error
}

func newSDKApp(t *testing.T) *sdkApp {
	app := &sdkApp{secret: WebhookSecret}
	app.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		app.mu.Lock()
		defer app.mu.Unlock()
		event, err := webhook.ConstructEventWithOptions(body, r.Header.Get("Stripe-Signature"), app.secret,
			webhook.ConstructEventOptions{Tolerance: 200 * 365 * 24 * time.Hour})
		if err != nil {
			app.refused = append(app.refused, err)
			return
		}
		app.versions = append(app.versions, event.APIVersion)
	}))
	t.Cleanup(app.Close)
	return app
}

func (app *sdkApp) take(h *harness) (string, []error) {
	h.t.Helper()
	if !h.act.WaitIdle(5 * time.Second) {
		h.t.Fatal("webhooks were not delivered")
	}
	app.mu.Lock()
	defer app.mu.Unlock()
	versions, refused := strings.Join(app.versions, " "), app.refused
	app.versions, app.refused = nil, nil
	return versions, refused
}

func TestStripeGoAcceptsOurWebhooks(t *testing.T) {
	h := newHarness(t, t.TempDir())
	app := newSDKApp(t)
	h.f.SetWebhookURL(app.URL+"/webhooks/stripe", nil)

	h.paid("pm_card_visa")
	if versions, refused := app.take(h); versions != stripego.APIVersion || refused != nil {
		t.Fatalf("an app that sends no version: %q %v", versions, refused)
	}

	client := stripego.NewClient("sk_test_doppel", stripego.WithBackends(stripego.NewBackendsWithConfig(
		&stripego.BackendConfig{URL: stripego.String(h.srv.URL)})))
	h.f.data.APIVersion = "2020-08-27"
	pay := func() {
		t.Helper()
		_, err := client.V1PaymentIntents.Create(t.Context(), &stripego.PaymentIntentCreateParams{Amount: stripego.Int64(500),
			Currency: stripego.String("usd"), Confirm: stripego.Bool(true), PaymentMethod: stripego.String("pm_card_visa")})
		if err != nil {
			t.Fatal(err)
		}
	}
	pay()
	if versions, refused := app.take(h); versions != stripego.APIVersion || refused != nil {
		t.Fatalf("an app that uses stripe-go: %q %v", versions, refused)
	}

	endpoint, err := client.V1WebhookEndpoints.Create(t.Context(), &stripego.WebhookEndpointCreateParams{
		URL: stripego.String("http://app.example/hooks"), EnabledEvents: stripego.StringSlice([]string{"*"}),
		APIVersion: stripego.String(stripego.APIVersion)})
	if err != nil {
		t.Fatal(err)
	}
	app.secret = endpoint.Secret
	h.ok("POST", "/v1/payment_intents", "amount", "500", "currency", "usd", "confirm", "true", "payment_method", "pm_card_visa")
	if versions, refused := app.take(h); versions != stripego.APIVersion || refused != nil {
		t.Fatalf("an endpoint registered with stripe-go's version: %q %v", versions, refused)
	}
}

func TestWebhookVersionIsTheRequests(t *testing.T) {
	var h *harness
	post := func(version, path, form string) map[string]any {
		t.Helper()
		req, _ := http.NewRequest("POST", h.srv.URL+path, strings.NewReader(form))
		req.Header.Set("Authorization", "Bearer sk_test_doppel")
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if version != "" {
			req.Header.Set("Stripe-Version", version)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s: %d %v %v", path, resp.StatusCode, out, err)
		}
		return out
	}
	version := func() any { t.Helper(); return h.takeEvents()[0]["api_version"] }
	send := func(v string) any {
		t.Helper()
		post(v, "/v1/payment_intents", "amount=5&currency=usd&confirm=true&payment_method=pm_card_visa")
		return version()
	}
	for _, order := range [][]string{{"2024-06-20", "2025-03-31.basil"}, {"2025-03-31.basil", "2024-06-20"}} {
		dir := t.TempDir()
		h = newHarness(t, dir)
		for _, v := range append(order, order[0]) {
			if got := send(v); got != v {
				t.Errorf("a request with %q caused an event with %q", v, got)
			}
		}
		for _, v := range []string{"", "nonsense", "2026-13-28"} {
			if got := send(v); got != newestAPIVersion {
				t.Errorf("Stripe-Version %q: %q, want the newest", v, got)
			}
		}
		h.close()
		h = newHarness(t, dir)
		if got := send("2026-10-28.preview; some_beta=v1"); got != "2026-10-28.preview" {
			t.Errorf("a preview: %q", got)
		}
		if got := send(""); got != "2025-03-31.basil" {
			t.Errorf("seeded with %v, a request without a version gives %q", order, got)
		}
		h.close()
	}

	h = newHarness(t, t.TempDir())
	pi := post("2024-06-20", "/v1/payment_intents", "amount=5&currency=usd&confirm=true&payment_method=pm_card_authenticationRequired")
	price := h.ok("POST", "/v1/prices", "product_data[name]", "Pen", "currency", "usd", "unit_amount", "300")["id"].(string)
	session := post("2025-03-31.basil", "/v1/checkout/sessions", "mode=payment&success_url=http://x/&line_items[0][quantity]=1&line_items[0][price]="+price)
	send("2026-10-28.endive")
	h.visit(field(pi, "next_action", "use_stripe_sdk", "stripe_js").(string))
	if got := version(); got != "2024-06-20" {
		t.Errorf("finishing 3D Secure: %q, want the version that started it", got)
	}
	h.visit(session["url"].(string))
	if got := version(); got != "2025-03-31.basil" {
		t.Errorf("paying a Checkout Session: %q, want the version that created it", got)
	}
	for _, version := range []string{"2020-08-27", "2024-06-20", stripego.APIVersion} {
		if e := h.ok("POST", "/v1/webhook_endpoints", "url", "http://x/", "enabled_events[0]", "*", "api_version", version); e["api_version"] != version {
			t.Errorf("endpoint: %v", e)
		}
	}
	h.fails(400, "", "POST", "/v1/webhook_endpoints", "url", "http://x/", "enabled_events[0]", "*", "api_version", "latest")
}
