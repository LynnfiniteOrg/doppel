package stripe

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestIdempotencyKeyIsRecordedWithoutItsValue(t *testing.T) {
	h := ghostHarness(t, t.TempDir())
	const key = "order-1-secret-key"
	pay := []string{"amount", "100", "currency", "usd"}
	h.ok("POST", "/v1/payment_intents", pay...)
	h.callKeyed(key, "POST", "/v1/payment_intents", pay...)
	h.callKeyed(key, "POST", "/v1/payment_intents", pay...)
	h.callKeyed("", "POST", "/v1/payment_intents", pay...)
	if _, _, e := h.callKeyed(key, "POST", "/v1/payment_intents", "amount", "200", "currency", "usd"); !strings.Contains(e["error"].(map[string]any)["message"].(string), key) {
		t.Fatalf("the app should get Stripe's own message: %v", e)
	}
	h.callKeyed(key, "POST", "/v1/products", "name", "Mug")
	h.callKeyed(key, "GET", "/v1/customers")
	h.callKeyed(key, "DELETE", "/v1/coupons/none")
	h.callKeyed(key, "DELETE", "/v2/core/event_destinations/ed_1")
	h.version = "2001-01-01"
	h.callKeyed(key, "POST", "/v1/payment_intents", pay...)
	h.callKeyed("", "POST", "/v1/payment_intents", pay...)

	for _, sent := range []string{key, ""} {
		req, err := http.NewRequest("POST", h.srv.URL+"/v1/payment_intents", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "connect.stripe.com"
		req.Header.Set("Authorization", "Bearer sk_test_doppel")
		req.Header.Set("Idempotency-Key", sent)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Fatalf("the API isn't on connect.stripe.com: %d", resp.StatusCode)
		}
	}

	calls, err := h.f.rec.Load()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range calls {
		if c.Kind == record.Request {
			got = append(got, c.Method+" "+c.Path+" "+c.IdempotencyKey)
		}
	}
	want := []string{
		"POST /v1/payment_intents not sent", "POST /v1/payment_intents sent", "POST /v1/payment_intents sent", "POST /v1/payment_intents not sent",
		"POST /v1/payment_intents sent", "POST /v1/products sent", "GET /v1/customers ", "DELETE /v1/coupons/none ",
		"DELETE /v2/core/event_destinations/ed_1 sent", "POST /v1/payment_intents sent", "POST /v1/payment_intents not sent",
		"POST /v1/payment_intents sent", "POST /v1/payment_intents not sent",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("recorded:\n%s", strings.Join(got, "\n"))
	}
	if b, _ := json.Marshal(calls); strings.Contains(string(b), key) || !strings.Contains(string(b), "Try using a key other than '[key]'") {
		t.Fatalf("the recording has the key, or not the refusal: %s", b)
	}
}

func TestIdempotencyKeyIsRecordedBehindASlashTooMany(t *testing.T) {
	h := ghostHarness(t, t.TempDir())
	const key = "order-1-secret-key"
	pay := []string{"amount", "100", "currency", "usd"}
	for _, sent := range []string{key, ""} {
		if status, _, body := h.callKeyed(sent, "POST", "//v1/payment_intents", pay...); status != 200 {
			t.Fatalf("%d %v", status, body)
		}
	}
	if status, _, body := h.callKeyed(key, "POST", "//v1/payment_intents", "amount", "200", "currency", "usd"); status != 400 {
		t.Fatalf("%d %v", status, body)
	}
	calls, err := h.f.rec.Load()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range calls {
		if c.Kind == record.Request {
			got = append(got, c.Path+" "+c.IdempotencyKey)
		}
	}
	if want := "//v1/payment_intents sent, //v1/payment_intents not sent, //v1/payment_intents sent"; strings.Join(got, ", ") != want {
		t.Fatalf("recorded %q", got)
	}
	if b, _ := json.Marshal(calls); strings.Contains(string(b), key) {
		t.Fatalf("the recording has the key: %s", b)
	}
}

func TestReusedIdempotencyKeyIsNotRecordedOnAnyPath(t *testing.T) {
	h := ghostHarness(t, t.TempDir())
	const key = "order-1-secret-key"
	h.callKeyed(key, "POST", "/v1/payment_intents", "amount", "100", "currency", "usd")
	status, _, body := h.callKeyed(key, "POST", "/charges", "amount", "100")
	if status != 400 || !strings.Contains(body["error"].(map[string]any)["message"].(string), key) {
		t.Fatalf("%d %v", status, body)
	}
	calls, err := h.f.rec.Load()
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(calls); strings.Contains(string(b), key) || !strings.Contains(string(b), "'[key]'") {
		t.Fatalf("%s", b)
	}
}

func TestIdempotencyKeyIsRecordedWithoutAnAPIKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "calls.jsonl")
	rec, err := record.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rec.Close() })
	h := newHarness(t, t.TempDir())
	h.f.rec = rec
	const key = "order-1-secret-key"
	for _, sent := range []string{key, ""} {
		req, err := http.NewRequest("POST", h.srv.URL+"/v1/payment_intents", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Idempotency-Key", sent)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Fatalf("status %d", resp.StatusCode)
		}
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(path), "stray.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if out := string(b); strings.Contains(out, key) || strings.Count(out, `"idempotency_key":"sent"`) != 1 || strings.Count(out, `"idempotency_key":"not sent"`) != 1 {
		t.Fatalf("%s", out)
	}
}
