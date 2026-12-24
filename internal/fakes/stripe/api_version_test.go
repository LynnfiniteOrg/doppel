package stripe

import (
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
	pay := func() {
		t.Helper()
		_, err := client.V1PaymentIntents.Create(t.Context(), &stripego.PaymentIntentCreateParams{Amount: stripego.Int64(500),
			Currency: stripego.String("usd"), Confirm: stripego.Bool(true), ReturnURL: stripego.String("http://x"), PaymentMethod: stripego.String("pm_card_visa")})
		if err != nil {
			t.Fatal(err)
		}
	}
	pay()
	if versions, refused := app.take(h); versions != stripego.APIVersion || refused != nil {
		t.Fatalf("an app that uses stripe-go: %q %v", versions, refused)
	}
	h.f.versions.saved = "2020-08-27"
	pay()
	if versions, refused := app.take(h); versions != "" || refused == nil {
		t.Fatalf("an endpoint still on the snapshot's version: %q %v", versions, refused)
	}
	if err := h.f.SetAPIVersion(stripego.APIVersion); err != nil {
		t.Fatal(err)
	}
	pay()
	if versions, refused := app.take(h); versions != stripego.APIVersion || refused != nil {
		t.Fatalf("an endpoint upgraded with the setting: %q %v", versions, refused)
	}

	endpoint, err := client.V1WebhookEndpoints.Create(t.Context(), &stripego.WebhookEndpointCreateParams{
		URL: stripego.String("http://app.example/hooks"), EnabledEvents: stripego.StringSlice([]string{"*"}),
		APIVersion: stripego.String(stripego.APIVersion)})
	if err != nil {
		t.Fatal(err)
	}
	app.secret = endpoint.Secret
	h.ok("POST", "/v1/payment_intents", "amount", "500", "currency", "usd", "confirm", "true", "allowed_payment_method_types[0]", "card", "payment_method", "pm_card_visa")
	if versions, refused := app.take(h); versions != stripego.APIVersion || refused != nil {
		t.Fatalf("an endpoint registered with stripe-go's version: %q %v", versions, refused)
	}
}

func TestWebhookVersionFollowsTheApp(t *testing.T) {
	dir := t.TempDir()
	var h *harness
	send := func(version string) string {
		t.Helper()
		req, _ := http.NewRequest("POST", h.srv.URL+"/v1/payment_intents",
			strings.NewReader("amount=5&currency=usd&confirm=true&return_url=http://x&payment_method=pm_card_visa"))
		req.Header.Set("Authorization", "Bearer sk_test_doppel")
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if version != "" {
			req.Header.Set("Stripe-Version", version)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return h.takeEvents()[0]["api_version"].(string)
	}
	h = newHarness(t, dir)
	send("2024-06-20")
	h.close()
	for _, version := range []string{"2024-06-20", "", "2026-10-28.endive"} {
		h = newHarness(t, dir)
		for _, version := range []string{version, ""} {
			if got := send(version); got != "2024-06-20" {
				t.Errorf("a run that sends Stripe-Version %q moved the saved version to %q", version, got)
			}
		}
		h.close()
	}
	dir = t.TempDir()
	h = newHarness(t, dir)
	send("2024-06-20")
	if got := send("2026-10-28.endive"); got != "2026-10-28.endive" {
		t.Errorf("a second program's webhook got the first one's version: %q", got)
	}
	for _, version := range []string{"2020-08-27", "2024-06-20", stripego.APIVersion} {
		if e := h.ok("POST", "/v1/webhook_endpoints", "url", "http://x/", "enabled_events[0]", "*", "api_version", version); e["api_version"] != version {
			t.Errorf("endpoint: %v", e)
		}
	}
	h.fails(400, "", "POST", "/v1/webhook_endpoints", "url", "http://x/", "enabled_events[0]", "*", "api_version", "latest")
}
