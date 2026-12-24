package stripe

import (
	"encoding/json"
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
	// Refused, with an answer that quotes the key to the app.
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
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("recorded:\n%s", strings.Join(got, "\n"))
	}
	if b, _ := json.Marshal(calls); strings.Contains(string(b), key) || !strings.Contains(string(b), "Try using a key other than '[key]'") {
		t.Fatalf("the recording has the key, or not the refusal: %s", b)
	}
}
