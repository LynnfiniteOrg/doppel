package paddle

import (
	"bytes"
	"encoding/json"
	"fmt"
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
	path  string
	sig   string
	body  []byte
	event map[string]any
}

type harness struct {
	t      *testing.T
	f      *Fake
	srv    *httptest.Server
	hooks  *webhook.Queue
	rec    *record.Recorder
	mu     sync.Mutex
	got    []delivery
	closed bool
}

func newHarness(t *testing.T, dir string, cfg *Config) *harness {
	t.Helper()
	if cfg == nil {
		cfg = &Config{WebhookPath: "/webhooks/paddle"}
	}
	if err := cfg.Check(nil); err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var event map[string]any
		json.Unmarshal(b, &event)
		h.mu.Lock()
		h.got = append(h.got, delivery{path: r.URL.Path, sig: r.Header.Get("Paddle-Signature"), body: b, event: event})
		h.mu.Unlock()
	}))
	t.Cleanup(app.Close)
	var err error
	h.rec, err = record.Create(filepath.Join(t.TempDir(), "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.rec.Close() })
	act := record.NewActivity()
	h.hooks = webhook.New(act, record.NewGate())
	h.f, err = New(filepath.Join(dir, "paddle.json"), cfg, func() time.Time { return clock }, h.rec, act, h.hooks)
	if err != nil {
		t.Fatal(err)
	}
	h.f.SetApp(app.URL, nil)
	h.srv = httptest.NewServer(h.f)
	t.Cleanup(h.close)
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
	h.hooks.Close()
	h.hooks = webhook.New(record.NewActivity(), record.NewGate())
	h.f.hooks = h.hooks
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.got
	h.got = nil
	return out
}

func types(ds []delivery) string {
	var out []string
	for _, d := range ds {
		out = append(out, d.event["event_type"].(string))
	}
	return strings.Join(out, " ")
}

type response struct {
	status int
	body   map[string]any
	raw    []byte
}

func (r response) data() map[string]any { d, _ := r.body["data"].(map[string]any); return d }

func (r response) code() string {
	e, _ := r.body["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

func (h *harness) call(method, path string, body any) response {
	h.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, h.srv.URL+path, rd)
	req.Header.Set("Authorization", "bearer pdl_sdbx_apikey_doppel")
	req.Header.Set("Content-Type", "application/json")
	return h.send(req)
}

func (h *harness) send(req *http.Request) response {
	h.t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	r := response{status: resp.StatusCode, raw: raw}
	json.Unmarshal(raw, &r.body)
	return r
}

func (h *harness) expect(r response, status int) response {
	h.t.Helper()
	if r.status != status {
		h.t.Fatalf("status %d, want %d: %s", r.status, status, r.raw)
	}
	return r
}

func (h *harness) catalog() {
	h.t.Helper()
	h.expect(h.call("POST", "/products", map[string]any{"name": "Pro", "tax_category": "saas", "custom_data": map[string]any{"tier": "pro"}}), 201)
	h.expect(h.call("POST", "/prices", map[string]any{"description": "Monthly", "product_id": "pro_01doppel000000000000000001",
		"unit_price": map[string]any{"amount": "1000", "currency_code": "USD"}, "billing_cycle": map[string]any{"interval": "month", "frequency": 1}}), 201)
	h.expect(h.call("POST", "/prices", map[string]any{"description": "Monthly, with trial", "product_id": "pro_01doppel000000000000000001",
		"unit_price": map[string]any{"amount": "2500", "currency_code": "USD"}, "billing_cycle": map[string]any{"interval": "month", "frequency": 1},
		"trial_period": map[string]any{"interval": "day", "frequency": 14}}), 201)
	h.expect(h.call("POST", "/prices", map[string]any{"description": "Setup", "product_id": "pro_01doppel000000000000000001",
		"unit_price": map[string]any{"amount": "500", "currency_code": "USD"}}), 201)
}

func TestAuthAndErrors(t *testing.T) {
	h := newHarness(t, t.TempDir(), nil)
	req, _ := http.NewRequest("GET", h.srv.URL+"/products", nil)
	if r := h.send(req); r.status != 401 || r.code() != "authentication_missing" {
		t.Fatalf("no key: %d %s", r.status, r.raw)
	}
	req, _ = http.NewRequest("GET", h.srv.URL+"/products", nil)
	req.Header.Set("Authorization", "Basic abc")
	if r := h.send(req); r.status != 401 || r.code() != "authentication_malformed" {
		t.Fatalf("basic: %d %s", r.status, r.raw)
	}
	if h.rec.Strays() != 1 {
		t.Fatalf("strays %d", h.rec.Strays())
	}
	r := h.expect(h.call("GET", "/products/pro_nope", nil), 404)
	e := r.body["error"].(map[string]any)
	if e["type"] != "request_error" || e["code"] != "not_found" || e["documentation_url"] == "" || r.body["meta"].(map[string]any)["request_id"] == "" {
		t.Fatalf("not found: %s", r.raw)
	}
	if r := h.expect(h.call("POST", "/products", map[string]any{"name": "x"}), 400); r.code() != "invalid_field" {
		t.Fatalf("missing tax_category: %s", r.raw)
	}
	if r := h.expect(h.call("POST", "/products", map[string]any{"name": "x", "tax_category": "saas", "colour": "red"}), 400); !strings.Contains(string(r.raw), "doppel's fake Paddle does not support the field colour") {
		t.Fatalf("unknown field: %s", r.raw)
	}
	for _, path := range []string{"/reports", "/discounts", "/customers/ctm_x/portal-sessions", "/events"} {
		if r := h.call("GET", path, nil); r.status != 404 && r.status != 400 {
			t.Fatalf("%s: %d %s", path, r.status, r.raw)
		}
	}
}

func TestCatalogAndPaging(t *testing.T) {
	h := newHarness(t, t.TempDir(), nil)
	h.catalog()
	p := h.expect(h.call("GET", "/products/pro_01doppel000000000000000001?include=prices", nil), 200).data()
	if len(p["prices"].([]any)) != 3 || p["status"] != "active" || p["created_at"] != "2026-01-05T09:00:00.000000Z" {
		t.Fatalf("product: %v", p)
	}
	page := h.expect(h.call("GET", "/prices?per_page=2&recurring=true", nil), 200)
	pg := page.body["meta"].(map[string]any)["pagination"].(map[string]any)
	if len(page.body["data"].([]any)) != 2 || pg["has_more"] != false || pg["estimated_total"] != 2.0 {
		t.Fatalf("recurring prices: %s", page.raw)
	}
	page = h.expect(h.call("GET", "/prices?per_page=1", nil), 200)
	next := page.body["meta"].(map[string]any)["pagination"].(map[string]any)["next"].(string)
	if !strings.HasPrefix(next, h.srv.URL+"/prices?") || !strings.Contains(next, "after=pri_01doppel000000000000000001") {
		t.Fatalf("next: %s", next)
	}
	r := h.expect(h.call("GET", strings.TrimPrefix(next, h.srv.URL), nil), 200)
	if r.body["data"].([]any)[0].(map[string]any)["id"] != "pri_01doppel000000000000000002" {
		t.Fatalf("second page: %s", r.raw)
	}
	h.expect(h.call("PATCH", "/prices/pri_01doppel000000000000000003", map[string]any{"status": "archived"}), 200)
	h.expect(h.call("POST", "/customers", map[string]any{"email": "ada@example.com", "name": "Ada"}), 201)
	if r := h.expect(h.call("POST", "/customers", map[string]any{"email": "ADA@example.com"}), 409); r.code() != "customer_already_exists" {
		t.Fatalf("duplicate: %s", r.raw)
	}
	if r := h.expect(h.call("GET", "/customers?email=ada@example.com", nil), 200); len(r.body["data"].([]any)) != 1 {
		t.Fatalf("by email: %s", r.raw)
	}
	h.expect(h.call("POST", "/customers/ctm_01doppel000000000000000001/addresses", map[string]any{"country_code": "GB", "postal_code": "SW1A 1AA"}), 201)
	h.expect(h.call("POST", "/customers/ctm_01doppel000000000000000001/businesses", map[string]any{"name": "Analytical Engines Ltd"}), 201)
	if r := h.expect(h.call("POST", "/customers/ctm_01doppel000000000000000001/addresses", map[string]any{"country_code": "gb"}), 400); r.code() != "invalid_field" {
		t.Fatalf("bad country: %s", r.raw)
	}
	h.expect(h.call("PATCH", "/customers/ctm_01doppel000000000000000001/addresses/add_01doppel000000000000000001", map[string]any{"city": "London"}), 200)
	if got := types(h.deliveries()); got != "product.created price.created price.created price.created price.updated customer.created address.created business.created address.updated" {
		t.Fatalf("events: %s", got)
	}
}

func TestCheckoutCreatesSubscription(t *testing.T) {
	h := newHarness(t, t.TempDir(), nil)
	h.catalog()
	h.deliveries()
	txn := h.expect(h.call("POST", "/transactions", map[string]any{
		"items":       []any{map[string]any{"price_id": "pri_01doppel000000000000000001", "quantity": 2}, map[string]any{"price_id": "pri_01doppel000000000000000003", "quantity": 1}},
		"custom_data": map[string]any{"user_id": "7"},
	}), 201).data()
	if txn["status"] != "draft" || txn["checkout"].(map[string]any)["url"] != StableURL+"/pay?_ptxn=txn_01doppel000000000000000001" {
		t.Fatalf("transaction: %v", txn)
	}
	totals := txn["details"].(map[string]any)["totals"].(map[string]any)
	if totals["total"] != "2500" || totals["grand_total"] != "2500" || totals["currency_code"] != "USD" {
		t.Fatalf("totals: %v", totals)
	}
	req, _ := http.NewRequest("POST", h.srv.URL+CheckoutPath+"txn_01doppel000000000000000001", strings.NewReader(`{"email":"ada@example.com","country_code":"DE","postal_code":"10115"}`))
	done := h.expect(h.send(req), 200).data()
	if done["status"] != "completed" || done["subscription_id"] != "sub_01doppel000000000000000001" || done["invoice_number"] != "100-00001" {
		t.Fatalf("completed: %v", done)
	}
	paid := done["details"].(map[string]any)["totals"].(map[string]any)
	if paid["fee"] != "175" || paid["earnings"] != "2325" {
		t.Fatalf("fee: %v", paid)
	}
	ds := h.deliveries()
	want := "transaction.created customer.created address.created transaction.updated transaction.ready transaction.paid subscription.created subscription.activated transaction.updated transaction.completed"
	if got := types(ds); got != want {
		t.Fatalf("events:\n%s\nwant\n%s", got, want)
	}
	for _, d := range ds {
		if d.path != "/webhooks/paddle" || d.sig != Sign(d.body, WebhookSecret, clock.Unix()) || !strings.HasPrefix(d.sig, "ts=1767603600;h1=") {
			t.Fatalf("delivery %s %s", d.path, d.sig)
		}
	}
	sub := h.expect(h.call("GET", "/subscriptions/sub_01doppel000000000000000001?include=next_transaction", nil), 200).data()
	if sub["status"] != "active" || sub["next_billed_at"] != "2026-02-05T09:00:00.000000Z" || len(sub["items"].([]any)) != 1 ||
		sub["custom_data"].(map[string]any)["user_id"] != "7" {
		t.Fatalf("subscription: %v", sub)
	}
	if nt := sub["next_transaction"].(map[string]any)["details"].(map[string]any)["totals"].(map[string]any); nt["total"] != "2000" {
		t.Fatalf("next transaction: %v", nt)
	}
	if r := h.expect(h.call("PATCH", "/transactions/txn_01doppel000000000000000001", map[string]any{"custom_data": nil}), 400); r.code() != "transaction_immutable" {
		t.Fatalf("change a completed transaction: %s", r.raw)
	}
}

func TestTrialDeclineAndPreview(t *testing.T) {
	h := newHarness(t, t.TempDir(), nil)
	h.catalog()
	h.expect(h.call("POST", "/customers", map[string]any{"email": "bob@example.com"}), 201)
	h.expect(h.call("POST", "/customers/ctm_01doppel000000000000000001/addresses", map[string]any{"country_code": "US"}), 201)
	h.deliveries()
	txn := h.expect(h.call("POST", "/transactions", map[string]any{"items": []any{map[string]any{"price_id": "pri_01doppel000000000000000002"}},
		"customer_id": "ctm_01doppel000000000000000001", "address_id": "add_01doppel000000000000000001",
		"checkout": map[string]any{"url": "https://shop.example/pay"}}), 201).data()
	if txn["status"] != "ready" || txn["checkout"].(map[string]any)["url"] != "https://shop.example/pay?_ptxn=txn_01doppel000000000000000001" {
		t.Fatalf("ready: %v", txn)
	}
	if got := types(h.deliveries()); got != "transaction.created transaction.ready" {
		t.Fatalf("events: %s", got)
	}
	r := h.send(must(http.NewRequest("GET", h.srv.URL+"/pay?_ptxn=txn_01doppel000000000000000001&outcome=declined", nil)))
	if r.status != 200 || !strings.Contains(string(r.raw), "is ready") {
		t.Fatalf("declined: %d %s", r.status, r.raw)
	}
	if got := types(h.deliveries()); got != "transaction.payment_failed" {
		t.Fatalf("events: %s", got)
	}
	h.send(must(http.NewRequest("GET", h.srv.URL+"/pay?_ptxn=txn_01doppel000000000000000001", nil)))
	sub := h.expect(h.call("GET", "/subscriptions/sub_01doppel000000000000000001", nil), 200).data()
	if sub["status"] != "trialing" || sub["next_billed_at"] != "2026-01-19T09:00:00.000000Z" || sub["first_billed_at"] != nil {
		t.Fatalf("trial: %v", sub)
	}
	if got := types(h.deliveries()); got != "transaction.paid subscription.created subscription.trialing transaction.updated transaction.completed" {
		t.Fatalf("events: %s", got)
	}
	pre := h.expect(h.call("POST", "/transactions/preview", map[string]any{"items": []any{
		map[string]any{"price_id": "pri_01doppel000000000000000001", "quantity": 3},
		map[string]any{"price_id": "pri_01doppel000000000000000003", "include_in_totals": false}}}), 200).data()
	if pre["details"].(map[string]any)["totals"].(map[string]any)["total"] != "3000" {
		t.Fatalf("preview: %v", pre)
	}
	h.expect(h.call("POST", "/subscriptions/sub_01doppel000000000000000001/activate", nil), 200)
	if got := types(h.deliveries()); got != "subscription.activated transaction.created transaction.paid transaction.completed" {
		t.Fatalf("activate: %s", got)
	}
}

func must(r *http.Request, err error) *http.Request {
	if err != nil {
		panic(err)
	}
	return r
}

func (h *harness) subscribed() {
	h.t.Helper()
	h.catalog()
	h.expect(h.call("POST", "/transactions", map[string]any{"items": []any{map[string]any{"price_id": "pri_01doppel000000000000000001"}}}), 201)
	h.send(must(http.NewRequest("POST", h.srv.URL+CheckoutPath+"txn_01doppel000000000000000001", nil)))
	h.deliveries()
}

func TestSubscriptionChanges(t *testing.T) {
	h := newHarness(t, t.TempDir(), nil)
	h.subscribed()
	const sub = "/subscriptions/sub_01doppel000000000000000001"
	if r := h.expect(h.call("PATCH", sub, map[string]any{"items": []any{map[string]any{"price_id": "pri_01doppel000000000000000001", "quantity": 3}}}), 400); r.code() != "invalid_field" {
		t.Fatalf("no proration mode: %s", r.raw)
	}
	h.expect(h.call("PATCH", sub, map[string]any{"items": []any{map[string]any{"price_id": "pri_01doppel000000000000000001", "quantity": 3}},
		"proration_billing_mode": "prorated_immediately"}), 200)
	if got := types(h.deliveries()); got != "subscription.updated transaction.created transaction.paid transaction.completed" {
		t.Fatalf("update: %s", got)
	}
	upd := h.expect(h.call("GET", "/transactions?subscription_id=sub_01doppel000000000000000001&origin=subscription_update", nil), 200)
	tot := upd.body["data"].([]any)[0].(map[string]any)["details"].(map[string]any)["totals"].(map[string]any)
	if tot["total"] != "3000" || tot["credit"] != "1000" || tot["grand_total"] != "2000" {
		t.Fatalf("prorated: %v", tot)
	}
	h.expect(h.call("POST", sub+"/charge", map[string]any{"effective_from": "immediately", "items": []any{map[string]any{"price_id": "pri_01doppel000000000000000003"}}}), 200)
	h.deliveries()
	s := h.expect(h.call("POST", sub+"/cancel", map[string]any{}), 200).data()
	if sc := s["scheduled_change"].(map[string]any); sc["action"] != "cancel" || sc["effective_at"] != "2026-02-05T09:00:00.000000Z" {
		t.Fatalf("scheduled cancel: %v", s)
	}
	h.expect(h.call("PATCH", sub, map[string]any{"scheduled_change": nil}), 200)
	h.expect(h.call("POST", sub+"/pause", map[string]any{"effective_from": "immediately"}), 200)
	if r := h.expect(h.call("POST", sub+"/pause", map[string]any{"effective_from": "immediately"}), 400); r.code() != "subscription_not_active" {
		t.Fatalf("pause twice: %s", r.raw)
	}
	h.expect(h.call("POST", sub+"/resume", map[string]any{"effective_from": "immediately"}), 200)
	s = h.expect(h.call("POST", sub+"/cancel", map[string]any{"effective_from": "immediately"}), 200).data()
	if s["status"] != "canceled" || s["canceled_at"] == nil {
		t.Fatalf("canceled: %v", s)
	}
	if r := h.expect(h.call("POST", sub+"/pause", nil), 400); r.code() != "subscription_update_when_canceled" {
		t.Fatalf("pause canceled: %s", r.raw)
	}
	want := "subscription.updated subscription.updated subscription.paused subscription.resumed transaction.created transaction.paid transaction.completed subscription.canceled"
	if got := types(h.deliveries()); got != want {
		t.Fatalf("events:\n%s\nwant\n%s", got, want)
	}
}

func TestRefundAndDestinations(t *testing.T) {
	h := newHarness(t, t.TempDir(), &Config{})
	set := h.expect(h.call("POST", "/notification-settings", map[string]any{"description": "app", "destination": "https://shop.example/hooks/paddle",
		"type": "url", "subscribed_events": []any{"transaction.completed", "adjustment.updated"}}), 201).data()
	secret := set["endpoint_secret_key"].(string)
	if !strings.HasPrefix(secret, "pdl_ntfset_01doppel") || set["subscribed_events"].([]any)[0].(map[string]any)["name"] != "transaction.completed" {
		t.Fatalf("setting: %v", set)
	}
	h.subscribed()
	txn := h.expect(h.call("GET", "/transactions/txn_01doppel000000000000000001", nil), 200).data()
	line := txn["details"].(map[string]any)["line_items"].([]any)[0].(map[string]any)["id"].(string)
	adj := h.expect(h.call("POST", "/adjustments", map[string]any{"action": "refund", "transaction_id": "txn_01doppel000000000000000001",
		"reason": "duplicate", "items": []any{map[string]any{"item_id": line, "type": "partial", "amount": "400"}}}), 201).data()
	if adj["status"] != "pending_approval" || adj["totals"].(map[string]any)["total"] != "400" {
		t.Fatalf("refund: %v", adj)
	}
	if r := h.expect(h.call("POST", "/adjustments", map[string]any{"action": "refund", "transaction_id": "txn_01doppel000000000000000001",
		"reason": "x", "items": []any{map[string]any{"item_id": line, "type": "partial", "amount": "700"}}}), 400); r.code() != "invalid_field" {
		t.Fatalf("refund too much: %s", r.raw)
	}
	if r := h.expect(h.call("POST", "/adjustments", map[string]any{"action": "credit", "transaction_id": "txn_01doppel000000000000000001", "reason": "x"}), 400); r.code() != "invalid_field" {
		t.Fatalf("credit: %s", r.raw)
	}
	h.expect(h.call("POST", "/adjustments", map[string]any{"action": "refund", "transaction_id": "txn_01doppel000000000000000001", "reason": "rest", "type": "full"}), 201)
	ds := h.deliveries()
	if got := types(ds); got != "adjustment.updated adjustment.updated" {
		t.Fatalf("events: %s", got)
	}
	for _, d := range ds {
		if d.path != "/hooks/paddle" || d.sig != Sign(d.body, secret, clock.Unix()) {
			t.Fatalf("delivery %s %s", d.path, d.sig)
		}
	}
	h.expect(h.call("DELETE", "/notification-settings/"+set["id"].(string), nil), 204)
	if r := h.expect(h.call("GET", "/notification-settings", nil), 200); len(r.body["data"].([]any)) != 0 {
		t.Fatalf("settings: %s", r.raw)
	}
}

func TestStateCarriesOver(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, dir, nil)
	h.catalog()
	h.close()
	h2 := newHarness(t, dir, nil)
	if p := h2.expect(h2.call("POST", "/products", map[string]any{"name": "Team", "tax_category": "saas"}), 201).data(); p["id"] != "pro_01doppel000000000000000002" {
		t.Fatalf("counters continue: %v", p)
	}
	if r := h2.expect(h2.call("GET", "/prices", nil), 200); len(r.body["data"].([]any)) != 3 {
		t.Fatalf("prices: %s", r.raw)
	}
}

func TestCheckoutWaitsForQueuedWebhooks(t *testing.T) {
	var mu sync.Mutex
	var got []string
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e map[string]any
		json.NewDecoder(r.Body).Decode(&e)
		mu.Lock()
		got = append(got, e["event_type"].(string))
		mu.Unlock()
	}))
	defer app.Close()
	rec, _ := record.Create(filepath.Join(t.TempDir(), "calls.jsonl"))
	defer rec.Close()
	act, gate := record.NewActivity(), record.NewGate()
	hooks := webhook.New(act, gate)
	f, err := New(filepath.Join(t.TempDir(), "paddle.json"), &Config{WebhookPath: "/hooks"}, func() time.Time { return clock }, rec, act, hooks)
	if err != nil {
		t.Fatal(err)
	}
	f.SetApp(app.URL, nil)
	srv := httptest.NewServer(f)
	defer srv.Close()
	h := &harness{t: t, f: f, srv: srv}
	h.catalog()
	h.expect(h.call("POST", "/transactions", map[string]any{"items": []any{map[string]any{"price_id": "pri_01doppel000000000000000003"}}}), 201)
	act.WaitIdle(5 * time.Second)
	gate.Enter()
	h.expect(h.call("PATCH", "/transactions/txn_01doppel000000000000000001", map[string]any{"custom_data": map[string]any{"a": "b"}}), 200)
	done := make(chan struct{})
	go func() {
		http.Post(srv.URL+CheckoutPath+"txn_01doppel000000000000000001", "application/json", nil)
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("the checkout went ahead of a queued webhook")
	case <-time.After(300 * time.Millisecond):
	}
	gate.Leave()
	<-done
	hooks.Close()
	mu.Lock()
	defer mu.Unlock()
	if i := indexOf(got, "transaction.updated"); i < 0 || i > indexOf(got, "customer.created") {
		t.Fatalf("events: %v", got)
	}
}

func indexOf(list []string, s string) int {
	for i, x := range list {
		if x == s {
			return i
		}
	}
	return -1
}

func quantities(sub map[string]any) string {
	var out []string
	for _, it := range sub["items"].([]any) {
		item := it.(map[string]any)
		out = append(out, fmt.Sprintf("%s=%v", strings.TrimLeft(strings.TrimPrefix(item["price"].(map[string]any)["id"].(string), "pri_01doppel"), "0"), item["quantity"]))
	}
	return strings.Join(out, " ")
}

func TestSubscriptionUpdateWithoutQuantity(t *testing.T) {
	const seat, addon = "pri_01doppel000000000000000001", "pri_01doppel000000000000000004"
	const sub = "/subscriptions/sub_01doppel000000000000000001"
	h := newHarness(t, t.TempDir(), nil)
	h.subscribed()
	h.expect(h.call("POST", "/prices", map[string]any{"product_id": "pro_01doppel000000000000000001", "description": "Add-on",
		"unit_price": map[string]any{"amount": "300", "currency_code": "USD"}, "billing_cycle": map[string]any{"interval": "month", "frequency": 1}}), 201)
	update := func(mode string, items ...any) response {
		return h.call("PATCH", sub, map[string]any{"proration_billing_mode": mode, "items": items})
	}
	h.expect(update("do_not_bill", map[string]any{"price_id": seat, "quantity": 5}), 200)
	h.deliveries()

	for name, c := range map[string]struct {
		code  string
		items []any
	}{
		"new item without a quantity": {"subscription_quantity_missing_for_new_items", []any{map[string]any{"price_id": seat}, map[string]any{"price_id": addon}}},
		"same price twice":            {"subscription_duplicate_price_ids", []any{map[string]any{"price_id": seat}, map[string]any{"price_id": seat, "quantity": 2}}},
		"same new price twice":        {"subscription_duplicate_price_ids", []any{map[string]any{"price_id": addon, "quantity": 1}, map[string]any{"price_id": addon, "quantity": 1}}},
	} {
		r := h.expect(update("prorated_immediately", c.items...), 400)
		e := r.body["error"].(map[string]any)
		if r.code() != c.code || e["documentation_url"] != "https://developer.paddle.com/errors/subscriptions/"+c.code {
			t.Errorf("%s: %s", name, r.raw)
		}
	}
	if r := h.expect(h.call("PATCH", sub+"/preview", map[string]any{"proration_billing_mode": "do_not_bill", "items": []any{map[string]any{"price_id": seat}}}), 404); !strings.Contains(string(r.raw), "does not support") {
		t.Errorf("preview of an update: %s", r.raw)
	}
	if got := types(h.deliveries()); got != "" {
		t.Fatalf("refused updates sent %s", got)
	}
	if got := quantities(h.expect(h.call("GET", sub, nil), 200).data()); got != "1=5" {
		t.Fatalf("after refused updates: %s", got)
	}

	if got := quantities(h.expect(update("full_immediately", map[string]any{"price_id": seat}, map[string]any{"price_id": addon, "quantity": 1}), 200).data()); got != "1=5 4=1" {
		t.Fatalf("add-on: %s", got)
	}
	bill := h.expect(h.call("GET", "/transactions?origin=subscription_update", nil), 200).body["data"].([]any)[0].(map[string]any)
	if total := bill["details"].(map[string]any)["totals"].(map[string]any)["total"]; total != "5300" {
		t.Fatalf("billed %v, want 5 seats and the add-on", total)
	}
	h.expect(h.call("PATCH", "/prices/"+seat, map[string]any{"quantity": map[string]any{"minimum": 1, "maximum": 3}}), 200)
	if got := quantities(h.expect(update("do_not_bill", map[string]any{"price_id": seat}, map[string]any{"price_id": addon, "quantity": 2}), 200).data()); got != "1=5 4=2" {
		t.Fatalf("a kept quantity outside new limits: %s", got)
	}
	h.expect(update("do_not_bill", map[string]any{"price_id": seat, "quantity": 5}), 400)
}

func TestSubscriptionHoldingAPriceTwice(t *testing.T) {
	const seat = "pri_01doppel000000000000000001"
	h := newHarness(t, t.TempDir(), nil)
	h.catalog()
	h.expect(h.call("POST", "/transactions", map[string]any{"items": []any{map[string]any{"price_id": seat, "quantity": 2}, map[string]any{"price_id": seat, "quantity": 3}}}), 201)
	h.send(must(http.NewRequest("POST", h.srv.URL+CheckoutPath+"txn_01doppel000000000000000001", nil)))
	got := quantities(h.expect(h.call("PATCH", "/subscriptions/sub_01doppel000000000000000001", map[string]any{
		"proration_billing_mode": "do_not_bill", "items": []any{map[string]any{"price_id": seat}}}), 200).data())
	if got != "1=5" {
		t.Fatalf("kept %s, want all 5", got)
	}
}
