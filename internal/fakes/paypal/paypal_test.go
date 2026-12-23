package paypal

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

var clock = time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)

type delivery struct {
	path   string
	header http.Header
	body   []byte
	event  map[string]any
}

type harness struct {
	t      *testing.T
	dir    string
	cfg    *Config
	f      *Fake
	srv    *httptest.Server
	hooks  *webhook.Queue
	rec    *record.Recorder
	calls  string
	mu     sync.Mutex
	got    []delivery
	app    *httptest.Server
	token  string
	closed bool
}

func newHarness(t *testing.T, dir string, cfg *Config) *harness {
	t.Helper()
	if cfg == nil {
		cfg = &Config{WebhookPath: "/webhooks/paypal"}
	}
	if err := cfg.Check(nil); err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, dir: dir, cfg: cfg}
	h.app = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var event map[string]any
		json.Unmarshal(b, &event)
		h.mu.Lock()
		h.got = append(h.got, delivery{path: r.URL.Path, header: r.Header.Clone(), body: b, event: event})
		h.mu.Unlock()
		w.WriteHeader(200)
	}))
	t.Cleanup(h.app.Close)
	h.calls = filepath.Join(t.TempDir(), "calls.jsonl")
	var err error
	h.rec, err = record.Create(h.calls)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.rec.Close() })
	act := record.NewActivity()
	h.hooks = webhook.New(act, record.NewGate())
	h.f, err = New(filepath.Join(dir, "paypal.json"), cfg, func() time.Time { return clock }, h.rec, act, h.hooks)
	if err != nil {
		t.Fatal(err)
	}
	h.f.SetApp(h.app.URL, nil)
	h.srv = httptest.NewServer(h.f)
	t.Cleanup(func() { h.close() })
	return h
}

func (h *harness) close() {
	if h.closed {
		return
	}
	h.closed = true
	h.srv.Close()
	h.hooks.Close()
	if err := h.f.Close(); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) deliveries() []delivery {
	h.t.Helper()
	h.hooks.Close()
	h.hooks = webhook.New(record.NewActivity(), record.NewGate())
	h.f.hooks = h.hooks
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.got
	h.got = nil
	return out
}

func eventTypesOf(ds []delivery) []string {
	var out []string
	for _, d := range ds {
		out = append(out, d.event["event_type"].(string))
	}
	return out
}

type response struct {
	status int
	header http.Header
	body   map[string]any
	raw    []byte
}

func (h *harness) do(method, path string, body any, header map[string]string) response {
	h.t.Helper()
	var rd io.Reader
	if s, ok := body.(string); ok {
		rd = strings.NewReader(s)
	} else if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, h.srv.URL+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	r := response{status: resp.StatusCode, header: resp.Header, raw: raw}
	json.Unmarshal(raw, &r.body)
	return r
}

func (h *harness) login() {
	h.t.Helper()
	req, _ := http.NewRequest("POST", h.srv.URL+"/v1/oauth2/token", strings.NewReader("grant_type=client_credentials"))
	req.SetBasicAuth("client-id", "client-secret")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != 200 || out["token_type"] != "Bearer" {
		h.t.Fatalf("token: %d %v", resp.StatusCode, out)
	}
	h.token = out["access_token"].(string)
}

func (h *harness) api(method, path string, body any, header ...string) response {
	h.t.Helper()
	m := map[string]string{"Authorization": "Bearer " + h.token}
	for i := 0; i+1 < len(header); i += 2 {
		m[header[i]] = header[i+1]
	}
	return h.do(method, path, body, m)
}

func (h *harness) expect(r response, status int) map[string]any {
	h.t.Helper()
	if r.status != status {
		h.t.Fatalf("status %d, want %d: %s", r.status, status, r.raw)
	}
	return r.body
}

func issueOf(body map[string]any) string {
	d, _ := body["details"].([]any)
	if len(d) == 0 {
		return ""
	}
	return d[0].(map[string]any)["issue"].(string)
}

func linkOf(body map[string]any, rel string) string {
	for _, l := range body["links"].([]any) {
		if m := l.(map[string]any); m["rel"] == rel {
			return m["href"].(string)
		}
	}
	return ""
}

var order = map[string]any{
	"intent": "CAPTURE",
	"purchase_units": []any{map[string]any{
		"reference_id": "booking-1", "custom_id": "user-7", "invoice_id": "INV-1",
		"amount": map[string]any{"currency_code": "USD", "value": "25.00",
			"breakdown": map[string]any{"item_total": map[string]any{"currency_code": "USD", "value": "20.00"},
				"tax_total": map[string]any{"currency_code": "USD", "value": "5.00"}}},
		"items": []any{map[string]any{"name": "Room", "quantity": "2", "unit_amount": map[string]any{"currency_code": "USD", "value": "10.00"}}},
	}},
	"application_context": map[string]any{"return_url": "https://shop.example/paypal/return", "cancel_url": "https://shop.example/paypal/cancel"},
}

func (h *harness) approve(link string, query string) string {
	h.t.Helper()
	path := strings.TrimPrefix(link, StableURL)
	r := h.do("GET", path+query, nil, nil)
	if r.status != 302 {
		h.t.Fatalf("approve: %d %s", r.status, r.raw)
	}
	return r.header.Get("Location")
}

func TestOAuthToken(t *testing.T) {
	h := newHarness(t, t.TempDir(), &Config{ClientID: "client-id", ClientSecret: "client-secret"})
	h.login()
	if h.token != "A21AADOPPEL000000000000000000001" {
		t.Fatalf("token %q", h.token)
	}
	req, _ := http.NewRequest("POST", h.srv.URL+"/v1/oauth2/token", strings.NewReader("grant_type=client_credentials"))
	req.SetBasicAuth("client-id", "wrong")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, _ := http.DefaultClient.Do(req)
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if resp.StatusCode != 401 || out["error"] != "invalid_client" {
		t.Fatalf("bad secret: %d %v", resp.StatusCode, out)
	}
	if r := h.do("POST", "/v2/checkout/orders", order, nil); r.status != 401 || r.body["name"] != "AUTHENTICATION_FAILURE" {
		t.Fatalf("no credentials: %d %s", r.status, r.raw)
	}
	if r := h.do("POST", "/v2/checkout/orders", order, map[string]string{"Authorization": "Bearer A21AAnot-issued"}); r.status != 401 {
		t.Fatalf("unknown token: %d %s", r.status, r.raw)
	}
	if h.rec.Strays() != 1 {
		t.Fatalf("strays %d, want the call without credentials", h.rec.Strays())
	}
}

func TestOrderCaptureRefund(t *testing.T) {
	h := newHarness(t, t.TempDir(), nil)
	h.login()
	created := h.expect(h.api("POST", "/v2/checkout/orders", order), 201)
	if created["id"] != "ODOPPEL0000000001" || created["status"] != "CREATED" || created["purchase_units"] != nil {
		t.Fatalf("minimal create: %v", created)
	}
	approve := linkOf(created, "approve")
	if approve != StableURL+"/checkoutnow?token=ODOPPEL0000000001" {
		t.Fatalf("approve link %q", approve)
	}
	if b := h.expect(h.api("POST", "/v2/checkout/orders/ODOPPEL0000000001/capture", nil), 422); issueOf(b) != "ORDER_NOT_APPROVED" {
		t.Fatalf("capture before approval: %v", b)
	}
	if to := h.approve(approve, ""); to != "https://shop.example/paypal/return?PayerID=DOPPELBUYER01&token=ODOPPEL0000000001" {
		t.Fatalf("redirect %q", to)
	}
	got := h.expect(h.api("GET", "/v2/checkout/orders/ODOPPEL0000000001", nil), 200)
	if got["status"] != "APPROVED" || got["payer"].(map[string]any)["email_address"] != "buyer@example.com" {
		t.Fatalf("approved order: %v", got)
	}
	captured := h.expect(h.api("POST", "/v2/checkout/orders/ODOPPEL0000000001/capture", nil, "Prefer", "return=minimal"), 201)
	pu := captured["purchase_units"].([]any)[0].(map[string]any)
	capture := pu["payments"].(map[string]any)["captures"].([]any)[0].(map[string]any)
	if captured["status"] != "COMPLETED" || capture["id"] != "CDOPPEL0000000001" || capture["status"] != "COMPLETED" || capture["invoice_id"] != "INV-1" {
		t.Fatalf("capture: %v", captured)
	}
	if fee := capture["seller_receivable_breakdown"].(map[string]any)["paypal_fee"].(map[string]any)["value"]; fee != "1.36" {
		t.Fatalf("fee %v", fee)
	}
	if b := h.expect(h.api("POST", "/v2/checkout/orders/ODOPPEL0000000001/capture", nil), 422); issueOf(b) != "ORDER_ALREADY_CAPTURED" {
		t.Fatalf("second capture: %v", b)
	}
	partial := h.expect(h.api("POST", "/v2/payments/captures/CDOPPEL0000000001/refund", map[string]any{"amount": map[string]any{"currency_code": "USD", "value": "5.00"}}, "Prefer", "return=representation"), 201)
	if partial["status"] != "COMPLETED" || partial["amount"].(map[string]any)["value"] != "5.00" {
		t.Fatalf("refund: %v", partial)
	}
	if b := h.expect(h.api("POST", "/v2/payments/captures/CDOPPEL0000000001/refund", map[string]any{"amount": map[string]any{"currency_code": "USD", "value": "30.00"}}), 422); issueOf(b) != "REFUND_AMOUNT_EXCEEDED" {
		t.Fatalf("refund too much: %v", b)
	}
	rest := h.expect(h.api("POST", "/v2/payments/captures/CDOPPEL0000000001/refund", map[string]any{}), 201)
	if rest["id"] != "RDOPPEL0000000002" {
		t.Fatalf("second refund: %v", rest)
	}
	if b := h.expect(h.api("GET", "/v2/payments/refunds/RDOPPEL0000000002", nil), 200); b["amount"].(map[string]any)["value"] != "20.00" {
		t.Fatalf("refund: %v", b)
	}
	if b := h.expect(h.api("GET", "/v2/payments/captures/CDOPPEL0000000001", nil), 200); b["status"] != "REFUNDED" {
		t.Fatalf("capture: %v", b)
	}
	if b := h.expect(h.api("POST", "/v2/payments/captures/CDOPPEL0000000001/refund", nil), 422); issueOf(b) != "CAPTURE_FULLY_REFUNDED" {
		t.Fatalf("refund again: %v", b)
	}
	full := h.expect(h.api("GET", "/v2/checkout/orders/ODOPPEL0000000001", nil), 200)
	if refunds := full["purchase_units"].([]any)[0].(map[string]any)["payments"].(map[string]any)["refunds"].([]any); len(refunds) != 2 {
		t.Fatalf("order refunds: %v", refunds)
	}
	ds := h.deliveries()
	if got := strings.Join(eventTypesOf(ds), " "); got != "CHECKOUT.ORDER.APPROVED PAYMENT.CAPTURE.COMPLETED PAYMENT.CAPTURE.REFUNDED PAYMENT.CAPTURE.REFUNDED" {
		t.Fatalf("events: %s", got)
	}
	for _, d := range ds {
		if d.path != "/webhooks/paypal" {
			t.Fatalf("delivered to %s", d.path)
		}
		verifyItself(t, h, d, ConfiguredWebhookID)
	}
}

func verifyItself(t *testing.T, h *harness, d delivery, webhookID string) {
	t.Helper()
	certURL := d.header.Get("Paypal-Cert-Url")
	if !strings.HasPrefix(certURL, "https://api.sandbox.paypal.com/v1/notifications/certs/") {
		t.Fatalf("cert url %q", certURL)
	}
	r := h.do("GET", strings.TrimPrefix(certURL, "https://api.sandbox.paypal.com"), nil, nil)
	block, _ := pem.Decode(r.raw)
	if r.status != 200 || block == nil {
		t.Fatalf("certificate: %d %s", r.status, r.raw)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	msg := fmt.Sprintf("%s|%s|%s|%d", d.header.Get("Paypal-Transmission-Id"), d.header.Get("Paypal-Transmission-Time"), webhookID, crc32.ChecksumIEEE(d.body))
	sig, _ := base64.StdEncoding.DecodeString(d.header.Get("Paypal-Transmission-Sig"))
	digest := sha256.Sum256([]byte(msg))
	if err := rsa.VerifyPKCS1v15(cert.PublicKey.(*rsa.PublicKey), crypto.SHA256, digest[:], sig); err != nil {
		t.Fatalf("signature of %s: %v", d.event["event_type"], err)
	}
}

func TestVerifyWebhookSignature(t *testing.T) {
	h := newHarness(t, t.TempDir(), &Config{})
	h.login()
	hook := h.expect(h.api("POST", "/v1/notifications/webhooks", map[string]any{
		"url": "https://shop.example/hooks/paypal?src=pp", "event_types": []any{map[string]any{"name": "CHECKOUT.ORDER.APPROVED"}, map[string]any{"name": "PAYMENT.CAPTURE.COMPLETED"}},
	}), 201)
	if hook["id"] != "WDOPPEL0000000001" {
		t.Fatalf("webhook: %v", hook)
	}
	if b := h.expect(h.api("POST", "/v1/notifications/webhooks", map[string]any{"url": "https://shop.example/hooks/paypal?src=pp", "event_types": []any{map[string]any{"name": "*"}}}), 400); b["name"] != "WEBHOOK_URL_ALREADY_EXISTS" {
		t.Fatalf("duplicate: %v", b)
	}
	if b := h.expect(h.api("POST", "/v1/notifications/webhooks", map[string]any{"url": "https://shop.example/x", "event_types": []any{map[string]any{"name": "NOPE"}}}), 400); b["name"] != "VALIDATION_ERROR" {
		t.Fatalf("bad event type: %v", b)
	}
	if b := h.expect(h.api("GET", "/v1/notifications/webhooks", nil), 200); len(b["webhooks"].([]any)) != 1 {
		t.Fatalf("list: %v", b)
	}
	created := h.expect(h.api("POST", "/v2/checkout/orders", order), 201)
	h.approve(linkOf(created, "approve"), "")
	ds := h.deliveries()
	if len(ds) != 1 || ds[0].path != "/hooks/paypal" {
		t.Fatalf("deliveries: %v", ds)
	}
	d := ds[0]
	verifyItself(t, h, d, "WDOPPEL0000000001")
	var event any
	json.Unmarshal(d.body, &event)
	req := map[string]any{
		"auth_algo": d.header.Get("Paypal-Auth-Algo"), "cert_url": d.header.Get("Paypal-Cert-Url"),
		"transmission_id": d.header.Get("Paypal-Transmission-Id"), "transmission_sig": d.header.Get("Paypal-Transmission-Sig"),
		"transmission_time": d.header.Get("Paypal-Transmission-Time"), "webhook_id": "WDOPPEL0000000001", "webhook_event": event,
	}
	if b := h.expect(h.api("POST", "/v1/notifications/verify-webhook-signature", req), 200); b["verification_status"] != "SUCCESS" {
		t.Fatalf("verify: %v", b)
	}
	event.(map[string]any)["summary"] = "tampered"
	if b := h.expect(h.api("POST", "/v1/notifications/verify-webhook-signature", req), 200); b["verification_status"] != "FAILURE" {
		t.Fatalf("verify tampered: %v", b)
	}
	delete(req, "webhook_id")
	if b := h.expect(h.api("POST", "/v1/notifications/verify-webhook-signature", req), 400); b["name"] != "VALIDATION_ERROR" {
		t.Fatalf("verify without id: %v", b)
	}
	h.expect(h.api("PATCH", "/v1/notifications/webhooks/WDOPPEL0000000001", []any{map[string]any{"op": "replace", "path": "/event_types", "value": []any{map[string]any{"name": "*"}}}}), 200)
	h.expect(h.api("DELETE", "/v1/notifications/webhooks/WDOPPEL0000000001", nil), 204)
	h.expect(h.api("GET", "/v1/notifications/webhooks/WDOPPEL0000000001", nil), 404)
}

func TestAuthorizeCaptureVoid(t *testing.T) {
	h := newHarness(t, t.TempDir(), nil)
	h.login()
	auth := map[string]any{"intent": "AUTHORIZE", "purchase_units": []any{map[string]any{"amount": map[string]any{"currency_code": "EUR", "value": "100.00"}}},
		"payment_source": map[string]any{"paypal": map[string]any{"experience_context": map[string]any{"return_url": "https://shop.example/ok", "cancel_url": "https://shop.example/no", "user_action": "PAY_NOW"}}}}
	created := h.expect(h.api("POST", "/v2/checkout/orders", auth), 201)
	if created["status"] != "PAYER_ACTION_REQUIRED" || linkOf(created, "payer-action") == "" {
		t.Fatalf("create: %v", created)
	}
	h.approve(linkOf(created, "payer-action"), "&email=ada%40example.com")
	if b := h.expect(h.api("POST", "/v2/checkout/orders/ODOPPEL0000000001/capture", nil), 422); issueOf(b) != "ACTION_DOES_NOT_MATCH_INTENT" {
		t.Fatalf("capture an authorize order: %v", b)
	}
	done := h.expect(h.api("POST", "/v2/checkout/orders/ODOPPEL0000000001/authorize", nil, "Prefer", "return=representation"), 201)
	a := done["purchase_units"].([]any)[0].(map[string]any)["payments"].(map[string]any)["authorizations"].([]any)[0].(map[string]any)
	if a["id"] != "ADOPPEL0000000001" || a["status"] != "CREATED" || done["payer"].(map[string]any)["email_address"] != "ada@example.com" {
		t.Fatalf("authorize: %v", done)
	}
	c := h.expect(h.api("POST", "/v2/payments/authorizations/ADOPPEL0000000001/capture", map[string]any{"amount": map[string]any{"currency_code": "EUR", "value": "40.00"}}), 201)
	if c["status"] != "COMPLETED" || c["body"] != nil {
		t.Fatalf("capture: %v", c)
	}
	if b := h.expect(h.api("GET", "/v2/payments/authorizations/ADOPPEL0000000001", nil), 200); b["status"] != "PARTIALLY_CAPTURED" {
		t.Fatalf("authorization: %v", b)
	}
	h.expect(h.api("POST", "/v2/payments/authorizations/ADOPPEL0000000001/void", nil), 204)
	if b := h.expect(h.api("POST", "/v2/payments/authorizations/ADOPPEL0000000001/void", nil), 422); issueOf(b) != "PREVIOUSLY_VOIDED" {
		t.Fatalf("void again: %v", b)
	}
	if b := h.expect(h.api("POST", "/v2/payments/authorizations/ADOPPEL0000000001/capture", nil), 422); issueOf(b) != "AUTHORIZATION_VOIDED" {
		t.Fatalf("capture voided: %v", b)
	}
	if got := strings.Join(eventTypesOf(h.deliveries()), " "); got != "CHECKOUT.ORDER.APPROVED PAYMENT.AUTHORIZATION.CREATED PAYMENT.CAPTURE.COMPLETED PAYMENT.AUTHORIZATION.VOIDED" {
		t.Fatalf("events: %s", got)
	}
}

func TestFailurePaths(t *testing.T) {
	h := newHarness(t, t.TempDir(), nil)
	h.login()
	o := h.expect(h.api("POST", "/v2/checkout/orders", order), 201)
	h.approve(linkOf(o, "approve"), "&funding=declined")
	b := h.expect(h.api("POST", "/v2/checkout/orders/ODOPPEL0000000001/capture", nil), 422)
	if issueOf(b) != "INSTRUMENT_DECLINED" || linkOf(b, "redirect") == "" {
		t.Fatalf("declined: %v", b)
	}
	h.approve(linkOf(b, "redirect"), "")
	h.expect(h.api("POST", "/v2/checkout/orders/ODOPPEL0000000001/capture", nil), 201)
	o = h.expect(h.api("POST", "/v2/checkout/orders", order), 201)
	h.approve(linkOf(o, "approve"), "")
	if b := h.expect(h.api("POST", "/v2/checkout/orders/ODOPPEL0000000002/capture", nil), 422); issueOf(b) != "DUPLICATE_INVOICE_ID" {
		t.Fatalf("duplicate invoice: %v", b)
	}
	o = h.expect(h.api("POST", "/v2/checkout/orders", map[string]any{"intent": "CAPTURE", "purchase_units": []any{map[string]any{"amount": map[string]any{"currency_code": "USD", "value": "3"}}}}), 201)
	if r := h.do("GET", strings.TrimPrefix(linkOf(o, "approve"), StableURL)+"&funding=denied", nil, nil); r.status != 200 {
		t.Fatalf("approve: %d %s", r.status, r.raw)
	}
	c := h.expect(h.api("POST", "/v2/checkout/orders/ODOPPEL0000000003/capture", nil), 201)
	if cap := c["purchase_units"].([]any)[0].(map[string]any)["payments"].(map[string]any)["captures"].([]any)[0].(map[string]any); cap["status"] != "DECLINED" {
		t.Fatalf("denied: %v", c)
	}
	if b := h.expect(h.api("POST", "/v2/checkout/orders", order, "PayPal-Mock-Response", `{"mock_application_codes":"TRANSACTION_REFUSED"}`), 422); issueOf(b) != "TRANSACTION_REFUSED" {
		t.Fatalf("mock: %v", b)
	}
	if b := h.expect(h.api("POST", "/v2/checkout/orders", order, "PayPal-Mock-Response", `{"mock_application_codes":"NOPE"}`), 400); issueOf(b) != "NOT_SUPPORTED_BY_DOPPEL" {
		t.Fatalf("unknown mock: %v", b)
	}
	if got := strings.Join(eventTypesOf(h.deliveries()), " "); got != "CHECKOUT.ORDER.APPROVED CHECKOUT.ORDER.APPROVED PAYMENT.CAPTURE.COMPLETED CHECKOUT.ORDER.APPROVED CHECKOUT.ORDER.APPROVED PAYMENT.CAPTURE.DENIED" {
		t.Fatalf("events: %s", got)
	}
}

func TestOrderValidation(t *testing.T) {
	h := newHarness(t, t.TempDir(), nil)
	h.login()
	cases := []struct {
		body   string
		status int
		issue  string
	}{
		{`{"purchase_units":[{"amount":{"currency_code":"USD","value":"1.00"}}]}`, 400, "MISSING_REQUIRED_PARAMETER"},
		{`{"intent":"SALE","purchase_units":[{"amount":{"currency_code":"USD","value":"1.00"}}]}`, 400, "INVALID_PARAMETER_VALUE"},
		{`{"intent":"CAPTURE","purchase_units":[{"amount":{"currency_code":"USD","value":"1.001"}}]}`, 422, "DECIMAL_PRECISION"},
		{`{"intent":"CAPTURE","purchase_units":[{"amount":{"currency_code":"JPY","value":"100.5"}}]}`, 422, "DECIMAL_PRECISION"},
		{`{"intent":"CAPTURE","purchase_units":[{"amount":{"currency_code":"USD","value":"9.00","breakdown":{"item_total":{"currency_code":"USD","value":"10.00"}}}}]}`, 422, "AMOUNT_MISMATCH"},
		{`{"intent":"CAPTURE","purchase_units":[{"amount":{"currency_code":"USD","value":"9.00"},"items":[{"name":"a","quantity":"1","unit_amount":{"currency_code":"USD","value":"9.00"}}]}]}`, 422, "ITEM_TOTAL_REQUIRED"},
		{`{"intent":"CAPTURE","purchase_units":[{"amount":{"currency_code":"USD","value":"9.00","breakdown":{"item_total":{"currency_code":"USD","value":"9.00"}}},"items":[{"name":"a","quantity":"2","unit_amount":{"currency_code":"USD","value":"9.00"}}]}]}`, 422, "ITEM_TOTAL_MISMATCH"},
		{`{"intent":"CAPTURE","purchase_units":[{"amount":{"currency_code":"USD","value":"1"}},{"amount":{"currency_code":"USD","value":"1"}}]}`, 422, "REFERENCE_ID_REQUIRED"},
		{`{"intent":"CAPTURE","purchase_units":[{"amount":{"currency_code":"USD","value":"1"}}],"payment_source":{"card":{"number":"4111111111111111"}}}`, 400, "NOT_SUPPORTED_BY_DOPPEL"},
		{`{"intent":"CAPTURE","purchase_units":[{"amount":{"currency_code":"USD","value":"1"},"payment_instruction":{}}]}`, 400, "NOT_SUPPORTED_BY_DOPPEL"},
		{`{"intent":"CAPTURE",`, 400, "MALFORMED_REQUEST_JSON"},
	}
	for _, c := range cases {
		b := h.expect(h.api("POST", "/v2/checkout/orders", c.body), c.status)
		if issueOf(b) != c.issue {
			t.Errorf("%s: %v, want %s", c.body, b, c.issue)
		}
	}
	if b := h.expect(h.api("GET", "/v2/checkout/orders/NOPE", nil), 404); issueOf(b) != "INVALID_RESOURCE_ID" {
		t.Fatalf("missing order: %v", b)
	}
	for _, path := range []string{"/v1/billing/plans", "/v1/payments/payouts", "/v2/invoicing/invoices", "/v3/vault/payment-tokens", "/v1/customer/disputes"} {
		if b := h.expect(h.api("GET", path, nil), 404); !strings.Contains(b["message"].(string), "doppel's fake PayPal does not support") {
			t.Fatalf("%s: %v", path, b)
		}
	}
}

func TestPatchOrder(t *testing.T) {
	h := newHarness(t, t.TempDir(), nil)
	h.login()
	h.expect(h.api("POST", "/v2/checkout/orders", order), 201)
	patch := []any{
		map[string]any{"op": "replace", "path": "/purchase_units/@reference_id=='booking-1'/amount", "value": map[string]any{"currency_code": "USD", "value": "30.00",
			"breakdown": map[string]any{"item_total": map[string]any{"currency_code": "USD", "value": "20.00"}, "tax_total": map[string]any{"currency_code": "USD", "value": "5.00"}, "shipping": map[string]any{"currency_code": "USD", "value": "5.00"}}}},
		map[string]any{"op": "add", "path": "/purchase_units/@reference_id=='booking-1'/description", "value": "Two nights"},
	}
	h.expect(h.api("PATCH", "/v2/checkout/orders/ODOPPEL0000000001", patch), 204)
	o := h.expect(h.api("GET", "/v2/checkout/orders/ODOPPEL0000000001", nil), 200)
	pu := o["purchase_units"].([]any)[0].(map[string]any)
	if pu["amount"].(map[string]any)["value"] != "30.00" || pu["description"] != "Two nights" {
		t.Fatalf("patched: %v", pu)
	}
	bad := []any{map[string]any{"op": "replace", "path": "/purchase_units/@reference_id=='booking-1'/amount", "value": map[string]any{"currency_code": "USD", "value": "31.00",
		"breakdown": map[string]any{"item_total": map[string]any{"currency_code": "USD", "value": "20.00"}}}}}
	if b := h.expect(h.api("PATCH", "/v2/checkout/orders/ODOPPEL0000000001", bad), 422); issueOf(b) != "AMOUNT_MISMATCH" {
		t.Fatalf("bad patch: %v", b)
	}
	if b := h.expect(h.api("PATCH", "/v2/checkout/orders/ODOPPEL0000000001", []any{map[string]any{"op": "replace", "path": "/status", "value": "APPROVED"}}), 422); issueOf(b) != "FIELD_NOT_PATCHABLE" {
		t.Fatalf("patch status: %v", b)
	}
}

func TestRequestIDIdempotency(t *testing.T) {
	h := newHarness(t, t.TempDir(), nil)
	h.login()
	first := h.api("POST", "/v2/checkout/orders", order, "PayPal-Request-Id", "order-1")
	again := h.api("POST", "/v2/checkout/orders", order, "PayPal-Request-Id", "order-1")
	if first.status != 201 || again.status != 201 || string(first.raw) != string(again.raw) {
		t.Fatalf("replay: %s / %s", first.raw, again.raw)
	}
	other := map[string]any{"intent": "AUTHORIZE", "purchase_units": order["purchase_units"]}
	if b := h.expect(h.api("POST", "/v2/checkout/orders", other, "PayPal-Request-Id", "order-1"), 422); issueOf(b) != "PAYPAL_REQUEST_ID_PREVIOUSLY_USED" {
		t.Fatalf("reused: %v", b)
	}
	if b := h.expect(h.api("POST", "/v2/checkout/orders", order), 201); b["id"] != "ODOPPEL0000000002" {
		t.Fatalf("one order per request id: %v", b)
	}
}

func TestCancelAndJSSDKApproval(t *testing.T) {
	h := newHarness(t, t.TempDir(), nil)
	h.login()
	o := h.expect(h.api("POST", "/v2/checkout/orders", order), 201)
	r := h.do("GET", "/checkoutnow/cancel?token="+o["id"].(string), nil, nil)
	if r.status != 302 || r.header.Get("Location") != "https://shop.example/paypal/cancel?token=ODOPPEL0000000001" {
		t.Fatalf("cancel: %d %v", r.status, r.header)
	}
	if b := h.expect(h.api("GET", "/v2/checkout/orders/ODOPPEL0000000001", nil), 200); b["status"] != "CREATED" {
		t.Fatalf("after cancel: %v", b)
	}
	o = h.expect(h.api("POST", "/v2/checkout/orders", map[string]any{"intent": "CAPTURE", "purchase_units": []any{map[string]any{"amount": map[string]any{"currency_code": "USD", "value": "1.00"}}}}), 201)
	if r := h.do("GET", "/checkoutnow?token="+o["id"].(string), nil, nil); r.status != 200 || !strings.Contains(string(r.raw), "approved") {
		t.Fatalf("approve without return_url: %d %s", r.status, r.raw)
	}
}

func TestStateCarriesOver(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, dir, nil)
	h.login()
	h.expect(h.api("POST", "/v2/checkout/orders", order), 201)
	token := h.token
	h.close()
	h2 := newHarness(t, dir, nil)
	h2.token = token
	if b := h2.expect(h2.api("POST", "/v2/checkout/orders", order), 201); b["id"] != "ODOPPEL0000000002" {
		t.Fatalf("counters continue: %v", b)
	}
	h2.login()
	if h2.token != "A21AADOPPEL000000000000000000002" {
		t.Fatalf("token %q", h2.token)
	}
}

func usd(value string) map[string]any { return cash("USD", value) }

func cash(currency, value string) map[string]any {
	return map[string]any{"currency_code": currency, "value": value}
}

func orderOf(amount map[string]any, items ...any) map[string]any {
	unit := map[string]any{"amount": amount}
	if items != nil {
		unit["items"] = items
	}
	return map[string]any{"intent": "CAPTURE", "purchase_units": []any{unit}}
}

func refusal(t *testing.T, name string, r response, issue, field string) {
	t.Helper()
	if r.status != 422 || r.body["name"] != "UNPROCESSABLE_ENTITY" || issueOf(r.body) != issue {
		t.Errorf("%s: %d %s, want 422 %s", name, r.status, r.raw, issue)
		return
	}
	if d := r.body["details"].([]any)[0].(map[string]any); d["field"] != field {
		t.Errorf("%s: field %v, want %s", name, d["field"], field)
	}
}

func TestOrderAmountsAndCurrencies(t *testing.T) {
	h := newHarness(t, t.TempDir(), nil)
	h.login()
	const unit = "/purchase_units/0"
	item := func(price, tax string) map[string]any {
		return map[string]any{"name": "a", "quantity": "1", "unit_amount": usd(price), "tax": usd(tax)}
	}
	with := func(total string, breakdown map[string]any) map[string]any {
		return map[string]any{"currency_code": "USD", "value": total, "breakdown": breakdown}
	}
	for _, c := range []struct {
		name         string
		body         map[string]any
		issue, field string
	}{
		{"zero", orderOf(usd("0.00")), "CANNOT_BE_ZERO_OR_NEGATIVE", unit + "/amount/value"},
		{"negative", orderOf(usd("-5.00")), "CANNOT_BE_ZERO_OR_NEGATIVE", unit + "/amount/value"},
		{"negative below one", orderOf(usd("-0.50")), "CANNOT_BE_ZERO_OR_NEGATIVE", unit + "/amount/value"},
		{"zero yen", orderOf(cash("JPY", "0")), "CANNOT_BE_ZERO_OR_NEGATIVE", unit + "/amount/value"},
		{"discounted to zero", orderOf(with("0.00", map[string]any{"item_total": usd("5.00"), "discount": usd("5.00")})), "CANNOT_BE_ZERO_OR_NEGATIVE", unit + "/amount/value"},
		{"negative shipping", orderOf(with("4.00", map[string]any{"item_total": usd("5.00"), "shipping": usd("-1.00")})), "CANNOT_BE_NEGATIVE", unit + "/amount/breakdown/shipping/value"},
		{"negative discount", orderOf(with("6.00", map[string]any{"item_total": usd("5.00"), "discount": usd("-1.00")})), "CANNOT_BE_NEGATIVE", unit + "/amount/breakdown/discount/value"},
		{"negative item", orderOf(with("4.00", map[string]any{"item_total": usd("4.00"), "tax_total": usd("0.00")}), item("5.00", "0.00"), item("-1.00", "0.00")), "CANNOT_BE_NEGATIVE", unit + "/items/1/unit_amount/value"},
		{"negative item tax", orderOf(with("5.00", map[string]any{"item_total": usd("5.00"), "tax_total": usd("0.00")}), item("5.00", "-1.00")), "CANNOT_BE_NEGATIVE", unit + "/items/0/tax/value"},
		{"made-up currency", orderOf(cash("ZZZ", "1.00")), "INVALID_CURRENCY_CODE", unit + "/amount/currency_code"},
		{"won", orderOf(cash("KRW", "1000")), "INVALID_CURRENCY_CODE", unit + "/amount/currency_code"},
		{"three decimals in dinar", orderOf(cash("BHD", "1.000")), "INVALID_CURRENCY_CODE", unit + "/amount/currency_code"},
		{"forint with decimals", orderOf(cash("HUF", "10.00")), "DECIMAL_PRECISION", unit + "/amount/value"},
	} {
		refusal(t, c.name, h.api("POST", "/v2/checkout/orders", c.body), c.issue, c.field)
	}
	if len(h.f.data.Orders) != 0 {
		t.Fatalf("refused orders were kept: %v", h.f.data.Orders)
	}

	free := orderOf(with("5.00", map[string]any{"item_total": usd("5.00"), "tax_total": usd("0.00"), "shipping": usd("0.00"), "handling": usd("0.00"),
		"insurance": usd("0.00"), "shipping_discount": usd("0.00"), "discount": usd("0.00")}), item("5.00", "0.00"), item("0.00", "0.00"))
	id := h.expect(h.api("POST", "/v2/checkout/orders", free), 201)["id"].(string)
	for _, code := range strings.Fields("AUD BRL CAD CNY CZK DKK EUR HKD HUF ILS JPY MYR MXN TWD NZD NOK PHP PLN RUB GBP SGD SEK CHF THB USD") {
		h.expect(h.api("POST", "/v2/checkout/orders", orderOf(cash(code, "10"))), 201)
	}

	patch := func(amount map[string]any) response {
		return h.api("PATCH", "/v2/checkout/orders/"+id, []any{map[string]any{"op": "replace", "path": "/purchase_units/@reference_id=='default'/amount", "value": amount}})
	}
	refusal(t, "patch to zero", patch(usd("0.00")), "CANNOT_BE_ZERO_OR_NEGATIVE", unit+"/amount/value")
	refusal(t, "patch the currency", patch(cash("KRW", "5")), "INVALID_CURRENCY_CODE", unit+"/amount/currency_code")
}

func TestPaymentAmounts(t *testing.T) {
	h := newHarness(t, t.TempDir(), nil)
	h.login()
	authorize := func(currency, value string) string {
		body := orderOf(cash(currency, value))
		body["intent"] = "AUTHORIZE"
		o := h.expect(h.api("POST", "/v2/checkout/orders", body), 201)
		h.do("GET", strings.TrimPrefix(linkOf(o, "approve"), StableURL), nil, nil)
		done := h.expect(h.api("POST", "/v2/checkout/orders/"+o["id"].(string)+"/authorize", nil), 201)
		pay := done["purchase_units"].([]any)[0].(map[string]any)["payments"].(map[string]any)
		return "/v2/payments/authorizations/" + pay["authorizations"].([]any)[0].(map[string]any)["id"].(string)
	}
	pay := func(path string, amount map[string]any) response {
		return h.api("POST", path, map[string]any{"amount": amount})
	}
	auth := authorize("USD", "100.00")
	yen := authorize("JPY", "1000")
	capture := func(name, path string) {
		for _, v := range []string{"0.00", "-10.00"} {
			refusal(t, name+" "+v, pay(path, usd(v)), "CANNOT_BE_ZERO_OR_NEGATIVE", "/amount/value")
		}
		refusal(t, name+" ZZZ", pay(path, cash("ZZZ", "1.00")), "INVALID_CURRENCY_CODE", "/amount/currency_code")
	}
	capture("capture", auth+"/capture")
	refusal(t, "capture yen", pay(yen+"/capture", cash("JPY", "10.50")), "DECIMALS_NOT_SUPPORTED", "/amount/value")
	refusal(t, "capture three decimals", pay(auth+"/capture", usd("1.001")), "DECIMAL_PRECISION", "/amount/value")
	if b := h.expect(pay(auth+"/capture", usd("110.00")), 422); issueOf(b) != "MAX_CAPTURE_AMOUNT_EXCEEDED" {
		t.Fatalf("capture too much: %v", b)
	}
	if a := h.expect(h.api("GET", auth, nil), 200); a["status"] != "CREATED" || len(h.f.data.Captures) != 0 {
		t.Fatalf("refused captures changed the authorization: %v", a)
	}
	c := h.expect(pay(auth+"/capture", usd("100.00")), 201)
	refund := "/v2/payments/captures/" + c["id"].(string) + "/refund"
	capture("refund", refund)
	h.expect(h.api("POST", refund, nil), 201)
	if ds := h.deliveries(); strings.Count(strings.Join(eventTypesOf(ds), " "), "PAYMENT.CAPTURE") != 2 {
		t.Fatalf("events: %v", eventTypesOf(ds))
	}
}

func TestEarlierStateWithAnUnsupportedCurrency(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, dir, nil)
	h.login()
	h.f.data.Orders["ODOPPEL0000000009"] = object{"id": "ODOPPEL0000000009", "intent": "CAPTURE", "status": "APPROVED",
		"purchase_units": []any{object{"reference_id": "default", "amount": object{"currency_code": "KRW", "value": "1000.00"}}}}
	h.close()
	h = newHarness(t, dir, nil)
	h.login()
	done := h.expect(h.api("POST", "/v2/checkout/orders/ODOPPEL0000000009/capture", nil), 201)
	pay := done["purchase_units"].([]any)[0].(map[string]any)["payments"].(map[string]any)
	got := pay["captures"].([]any)[0].(map[string]any)
	if amt := got["amount"].(map[string]any); amt["currency_code"] != "KRW" || amt["value"] != "1000.00" {
		t.Fatalf("capture: %v", got)
	}
	h.expect(h.api("POST", "/v2/payments/captures/"+got["id"].(string)+"/refund", nil), 201)
}
