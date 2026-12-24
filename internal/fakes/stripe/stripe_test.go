package stripe

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

var clock = time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)

type harness struct {
	t       *testing.T
	dir     string
	f       *Fake
	srv     *httptest.Server
	act     *record.Activity
	hooks   *webhook.Queue
	mu      sync.Mutex
	events  []map[string]any
	app     *httptest.Server
	sent    map[string]bool
	version string
}

func ghostHarness(t *testing.T, dir string) *harness {
	h := newHarness(t, dir)
	h.version = "2020-08-27"
	return h
}

func newHarness(t *testing.T, dir string) *harness {
	t.Helper()
	h := &harness{t: t, dir: dir, act: record.NewActivity(), sent: map[string]bool{}}
	h.app = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if want := Sign(b, WebhookSecret, clock); r.Header.Get("Stripe-Signature") != want {
			t.Errorf("webhook signature %q, want %q", r.Header.Get("Stripe-Signature"), want)
		}
		var event map[string]any
		if err := json.Unmarshal(b, &event); err != nil {
			t.Error(err)
		}
		h.mu.Lock()
		h.events = append(h.events, event)
		h.mu.Unlock()
	}))
	t.Cleanup(h.app.Close)
	rec, err := record.Create(filepath.Join(t.TempDir(), "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		calls, err := rec.Load()
		if err != nil {
			t.Error(err)
		}
		for _, c := range calls {
			if b, _ := json.Marshal([]any{c.Response, c.Newest}); strings.Contains(string(b), `"`+hidden) {
				t.Errorf("%s %s shows the fake's own fields: %s", c.Method, c.Path, b)
			}
			if c.Kind == record.Request && !h.sent[strings.Join([]string{c.Method, c.Path, asForm(c.Query), asForm(c.Request)}, " ")] {
				t.Errorf("%s %s was recorded with a request the app didn't send: %v %v", c.Method, c.Path, c.Query, c.Request)
			}
			if b, _ := json.Marshal(c.Request); c.Kind == record.Webhook && strings.Contains(string(b), `"`+hidden) {
				t.Errorf("a webhook shows the fake's own fields: %s", b)
			}
		}
		rec.Close()
	})
	h.hooks = webhook.New(h.act, record.NewGate())
	t.Cleanup(h.hooks.Close)
	h.f, err = New(filepath.Join(dir, "stripe.json"), func() time.Time { return clock }, rec, h.act, h.hooks)
	if err != nil {
		t.Fatal(err)
	}
	h.f.SetWebhookURL(h.app.URL+"/webhooks/stripe", nil)
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b))
		h.mu.Lock()
		h.sent[strings.Join([]string{r.Method, r.URL.Path, sentForm(r.URL.RawQuery), sentForm(string(b))}, " ")] = true
		h.mu.Unlock()
		h.f.ServeHTTP(w, r)
	}))
	t.Cleanup(h.srv.Close)
	h.f.SetBaseURL(h.srv.URL)
	return h
}

var listIndex = regexp.MustCompile(`(\[\d*\])+`)

func sentForm(raw string) string {
	var out []string
	for _, pair := range strings.Split(raw, "&") {
		if pair == "" {
			continue
		}
		k, v, _ := strings.Cut(pair, "=")
		k, _ = url.QueryUnescape(k)
		v, _ = url.QueryUnescape(v)
		out = append(out, listIndex.ReplaceAllString(k, "[]")+"="+v)
	}
	slices.Sort(out)
	return strings.Join(out, "&")
}

func asForm(recorded any) string {
	var out []string
	var walk func(name string, v any)
	walk = func(name string, v any) {
		switch v := v.(type) {
		case nil:
		case map[string]any:
			for k, x := range v {
				if name != "" {
					k = name + "[" + k + "]"
				}
				walk(k, x)
			}
		case []any:
			for _, x := range v {
				walk(name+"[]", x)
			}
		default:
			out = append(out, fmt.Sprintf("%s=%v", listIndex.ReplaceAllString(name, "[]"), v))
		}
	}
	walk("", recorded)
	slices.Sort(out)
	return strings.Join(out, "&")
}

func (h *harness) close() {
	h.srv.Close()
	h.hooks.Close()
	if err := h.f.Close(); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) call(method, path string, params ...string) (int, map[string]any) {
	h.t.Helper()
	form := url.Values{}
	for i := 0; i+1 < len(params); i += 2 {
		form.Add(params[i], params[i+1])
	}
	var body io.Reader
	target := h.srv.URL + path
	if method == "GET" || method == "DELETE" {
		if len(form) > 0 {
			target += "?" + form.Encode()
		}
	} else {
		body = strings.NewReader(form.Encode())
	}
	req, _ := http.NewRequest(method, target, body)
	req.Header.Set("Authorization", "Bearer sk_test_doppel")
	if h.version != "" {
		req.Header.Set("Stripe-Version", h.version)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		h.t.Fatal(err)
	}
	return resp.StatusCode, out
}

func (h *harness) ok(method, path string, params ...string) map[string]any {
	h.t.Helper()
	status, out := h.call(method, path, params...)
	if status != 200 {
		h.t.Fatalf("%s %s: %d %v", method, path, status, out)
	}
	return out
}

func (h *harness) fails(status int, code string, method, path string, params ...string) map[string]any {
	h.t.Helper()
	got, out := h.call(method, path, params...)
	e, _ := out["error"].(map[string]any)
	if got != status || e == nil || (code != "" && e["code"] != code) {
		h.t.Fatalf("%s %s: got %d %v, want %d %s", method, path, got, out, status, code)
	}
	return e
}

func (h *harness) visit(link string) (int, string) {
	h.t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(link)
	if err != nil {
		h.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Location")
}

func (h *harness) eventTypes() []string {
	h.t.Helper()
	if !h.act.WaitIdle(5 * time.Second) {
		h.t.Fatal("webhooks were not delivered")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var types []string
	for _, e := range h.events {
		types = append(types, e["type"].(string))
	}
	return types
}

func (h *harness) takeEvents() []map[string]any {
	h.eventTypes()
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.events
	h.events = nil
	return out
}

func ids(list map[string]any) string {
	var out []string
	for _, x := range list["data"].([]any) {
		out = append(out, x.(map[string]any)["id"].(string))
	}
	return strings.Join(out, " ")
}

func (h *harness) seedPlans() (base, plus map[string]any) {
	h.t.Helper()
	baseProd := h.ok("POST", "/v1/products", "name", "Base", "description", "Base subscription plan")
	base = h.ok("POST", "/v1/prices", "product", baseProd["id"].(string), "unit_amount", "800", "currency", "usd",
		"recurring[interval]", "month", "recurring[trial_period_days]", "7", "lookup_key", "base_monthly")
	plusProd := h.ok("POST", "/v1/products", "name", "Plus", "description", "Plus subscription plan")
	plus = h.ok("POST", "/v1/prices", "product", plusProd["id"].(string), "unit_amount", "1200", "currency", "usd",
		"recurring[interval]", "month", "lookup_key", "plus_monthly")
	return base, plus
}

func TestProductsAndPrices(t *testing.T) {
	h := newHarness(t, t.TempDir())
	prod := h.ok("POST", "/v1/products", "name", "Plus", "metadata[tier]", "2", "default_price_data[currency]", "usd",
		"default_price_data[unit_amount]", "1200", "default_price_data[recurring][interval]", "month")
	if prod["id"] != "prod_doppel00000000000001" || prod["object"] != "product" || prod["active"] != true ||
		prod["default_price"] != "price_doppel00000000000001" || prod["created"] != float64(clock.Unix()) {
		t.Fatalf("product: %v", prod)
	}
	price := h.ok("GET", "/v1/prices/price_doppel00000000000001", "expand[0]", "product")
	rec := price["recurring"].(map[string]any)
	if price["type"] != "recurring" || price["unit_amount"] != float64(1200) || price["unit_amount_decimal"] != "1200" ||
		rec["interval"] != "month" || rec["interval_count"] != float64(1) || price["product"].(map[string]any)["name"] != "Plus" {
		t.Fatalf("price: %v", price)
	}
	custom := h.ok("POST", "/v1/products", "id", "gold", "name", "Gold")
	if custom["id"] != "gold" {
		t.Fatalf("custom id: %v", custom)
	}
	h.fails(400, "resource_already_exists", "POST", "/v1/products", "id", "gold", "name", "Gold again")
	once := h.ok("POST", "/v1/prices", "product", "gold", "unit_amount", "5000", "currency", "usd", "lookup_key", "gold_once")
	if once["type"] != "one_time" || once["recurring"] != nil || once["lookup_key"] != "gold_once" {
		t.Fatalf("one-time price: %v", once)
	}
	h.fails(400, "lookup_key_already_exists", "POST", "/v1/prices", "product", "gold", "unit_amount", "1", "currency", "usd", "lookup_key", "gold_once")
	moved := h.ok("POST", "/v1/prices", "product", "gold", "unit_amount", "4000", "currency", "usd", "lookup_key", "gold_once", "transfer_lookup_key", "true")
	if old := h.ok("GET", "/v1/prices/"+once["id"].(string)); old["lookup_key"] != nil {
		t.Fatalf("the lookup key should have moved: %v", old)
	}

	updated := h.ok("POST", "/v1/products/gold", "active", "false", "metadata[a]", "1", "default_price", moved["id"].(string))
	if updated["active"] != false || updated["metadata"].(map[string]any)["a"] != "1" || updated["default_price"] != moved["id"] {
		t.Fatalf("updated product: %v", updated)
	}
	h.fails(400, "", "POST", "/v1/products/prod_doppel00000000000001", "default_price", moved["id"].(string))
	if p := h.ok("POST", "/v1/prices/"+moved["id"].(string), "nickname", "Gold", "active", "false"); p["nickname"] != "Gold" || p["active"] != false {
		t.Fatalf("updated price: %v", p)
	}

	if got := ids(h.ok("GET", "/v1/products")); got != "gold prod_doppel00000000000001" {
		t.Fatalf("products: %s", got)
	}
	if got := ids(h.ok("GET", "/v1/products", "active", "true")); got != "prod_doppel00000000000001" {
		t.Fatalf("active products: %s", got)
	}
	if got := ids(h.ok("GET", "/v1/prices", "lookup_keys[0]", "gold_once")); got != moved["id"] {
		t.Fatalf("by lookup key: %s", got)
	}
	if got := ids(h.ok("GET", "/v1/prices", "product", "gold", "type", "one_time")); got != "price_doppel00000000000003 price_doppel00000000000002" {
		t.Fatalf("by product: %s", got)
	}
	if got := ids(h.ok("GET", "/v1/prices", "active", "true", "type", "recurring")); got != "price_doppel00000000000001" {
		t.Fatalf("recurring: %s", got)
	}
	expanded := h.ok("GET", "/v1/prices", "expand[0]", "data.product", "limit", "1")
	if expanded["data"].([]any)[0].(map[string]any)["product"].(map[string]any)["id"] != "gold" || expanded["has_more"] != true ||
		expanded["url"] != "/v1/prices" || expanded["object"] != "list" {
		t.Fatalf("expanded list: %v", expanded)
	}
	products := h.ok("GET", "/v1/products", "expand[]", "data.default_price")
	if products["data"].([]any)[1].(map[string]any)["default_price"].(map[string]any)["unit_amount"] != float64(1200) {
		t.Fatalf("expanded default price: %v", products)
	}
	h.fails(404, "resource_missing", "GET", "/v1/products/prod_nope")
	h.fails(404, "resource_missing", "GET", "/v1/prices/prod_doppel00000000000001")
}

func TestListPagination(t *testing.T) {
	h := newHarness(t, t.TempDir())
	for i := 0; i < 5; i++ {
		h.ok("POST", "/v1/customers", "email", "c@example.com")
	}
	id := func(n string) string { return "cus_doppel0000000000000" + n }
	page := h.ok("GET", "/v1/customers", "limit", "2")
	if ids(page) != id("5")+" "+id("4") || page["has_more"] != true {
		t.Fatalf("first page: %v", page)
	}
	page = h.ok("GET", "/v1/customers", "limit", "2", "starting_after", id("4"))
	if ids(page) != id("3")+" "+id("2") || page["has_more"] != true {
		t.Fatalf("second page: %v", page)
	}
	page = h.ok("GET", "/v1/customers", "limit", "2", "starting_after", id("2"))
	if ids(page) != id("1") || page["has_more"] != false {
		t.Fatalf("last page: %v", page)
	}
	page = h.ok("GET", "/v1/customers", "limit", "2", "ending_before", id("1"))
	if ids(page) != id("3")+" "+id("2") || page["has_more"] != true {
		t.Fatalf("page before: %v", page)
	}
	page = h.ok("GET", "/v1/customers", "ending_before", id("4"))
	if ids(page) != id("5") || page["has_more"] != false {
		t.Fatalf("page before the second: %v", page)
	}
	if page := h.ok("GET", "/v1/customers", "email", "nobody@example.com"); len(page["data"].([]any)) != 0 {
		t.Fatalf("filtered: %v", page)
	}
	h.fails(400, "parameter_invalid_integer", "GET", "/v1/customers", "limit", "101")
	h.fails(400, "resource_missing", "GET", "/v1/customers", "starting_after", "cus_nope")
	h.fails(400, "", "GET", "/v1/customers", "starting_after", id("1"), "ending_before", id("2"))
	h.ok("POST", "/v1/payment_intents", "amount", "500", "currency", "usd", "confirm", "true", "allowed_payment_method_types[0]", "card", "payment_method", "pm_card_visa", "customer", id("1"))
	if got := ids(h.ok("GET", "/v1/payment_intents", "customer", id("1"))); got != "pi_doppel00000000000001" {
		t.Fatalf("payment intents: %s", got)
	}
	if got := ids(h.ok("GET", "/v1/charges", "payment_intent", "pi_doppel00000000000001")); got != "ch_doppel00000000000001" {
		t.Fatalf("charges: %s", got)
	}
	h.ok("POST", "/v1/refunds", "payment_intent", "pi_doppel00000000000001")
	if got := ids(h.ok("GET", "/v1/refunds", "charge", "ch_doppel00000000000001")); got != "re_doppel00000000000001" {
		t.Fatalf("refunds: %s", got)
	}
	pi := h.ok("GET", "/v1/payment_intents/pi_doppel00000000000001", "expand[0]", "latest_charge", "expand[1]", "customer")
	if pi["latest_charge"].(map[string]any)["object"] != "charge" || pi["customer"].(map[string]any)["object"] != "customer" {
		t.Fatalf("expanded payment intent: %v", pi)
	}
}

func TestUnsupportedFailsLoudly(t *testing.T) {
	h := newHarness(t, t.TempDir())
	base, _ := h.seedPlans()
	e := h.fails(400, "parameter_unknown", "POST", "/v1/products", "name", "X", "tax_code_typo", "1")
	if e["param"] != "tax_code_typo" || e["message"] != "Received unknown parameter: tax_code_typo" || e["type"] != "invalid_request_error" {
		t.Fatalf("error: %v", e)
	}
	e = h.fails(400, "parameter_unknown", "POST", "/v1/checkout/sessions", "mode", "subscription", "success_url", "https://x",
		"line_items[0][price]", base["id"].(string), "line_items[0][quantity]", "1", "line_items[0][adjustable_quantity][enabled]", "true")
	if e["param"] != "line_items[0][adjustable_quantity]" {
		t.Fatalf("nested: %v", e)
	}
	h.fails(400, "parameter_unknown", "GET", "/v1/prices", "created[gte]", "1")
	h.fails(400, "parameter_unknown", "GET", "/v1/customers/cus_x", "foo", "1")
	h.fails(404, "", "GET", "/v1/invoices/search", "query", "customer:'x'")
	h.fails(404, "", "POST", "/v1/subscription_schedules")
	h.fails(400, "", "POST", "/v1/checkout/sessions", "mode", "setup", "success_url", "https://x")
	h.fails(400, "", "POST", "/v1/prices", "product", base["product"].(string), "currency", "usd", "unit_amount", "1", "billing_scheme", "tiered")
	e = h.fails(400, "", "GET", "/v1/prices/"+base["id"].(string), "expand[0]", "currency")
	if e["message"] != "This property cannot be expanded (currency)." {
		t.Fatalf("expand: %v", e)
	}
	h.fails(400, "", "GET", "/v1/prices/"+base["id"].(string), "expand[0]", "nope")
	h.fails(400, "", "GET", "/v1/prices", "expand[0]", "product")
	h.fails(400, "", "GET", "/v1/prices/"+base["id"].(string), "expand[0]", "a.b.c.d.e")
}

func TestCheckoutSubscription(t *testing.T) {
	h := newHarness(t, t.TempDir())
	h.version = "2024-06-20"
	base, plus := h.seedPlans()
	s := h.ok("POST", "/v1/checkout/sessions", "mode", "subscription", "payment_method_types[0]", "card",
		"line_items[0][price]", plus["id"].(string), "line_items[0][quantity]", "1",
		"success_url", "http://app.test/api/stripe/checkout?session_id={CHECKOUT_SESSION_ID}",
		"cancel_url", "http://app.test/pricing", "client_reference_id", "42", "allow_promotion_codes", "true",
		"subscription_data[trial_period_days]", "14", "customer_email", "ada@example.com")
	id := s["id"].(string)
	if id != "cs_doppel00000000000001" || s["status"] != "open" || s["url"] != h.srv.URL+"/checkout/"+id ||
		s["amount_total"] != float64(1200) || s["customer"] != nil || s["payment_status"] != "unpaid" || s["subscription"] != nil {
		t.Fatalf("session: %v", s)
	}
	if _, hidden := s["_doppel_line_items"]; hidden {
		t.Fatal("the fake's own fields leaked")
	}
	items := h.ok("GET", "/v1/checkout/sessions/"+id+"/line_items")
	item := items["data"].([]any)[0].(map[string]any)
	if item["object"] != "item" || item["description"] != "Plus" || item["price"].(map[string]any)["id"] != plus["id"] || item["quantity"] != float64(1) {
		t.Fatalf("line items: %v", items)
	}
	if got := h.eventTypes(); len(got) != 0 {
		t.Fatalf("events before paying: %v", got)
	}

	status, loc := h.visit(s["url"].(string))
	if status != 303 || loc != "http://app.test/api/stripe/checkout?session_id="+id {
		t.Fatalf("hosted page: %d %s", status, loc)
	}
	want := "customer.subscription.created invoice.paid invoice.payment_succeeded checkout.session.completed"
	if got := strings.Join(h.eventTypes(), " "); got != want {
		t.Fatalf("events:\n%s\nwant\n%s", got, want)
	}
	if status, _ := h.visit(s["url"].(string)); status != 400 {
		t.Fatalf("a completed session paid again: %d", status)
	}

	s = h.ok("GET", "/v1/checkout/sessions/"+id, "expand[0]", "customer", "expand[1]", "subscription", "expand[2]", "line_items")
	cus := s["customer"].(map[string]any)
	sub := s["subscription"].(map[string]any)
	if s["status"] != "complete" || s["url"] != nil || s["payment_status"] != "no_payment_required" || cus["email"] != "ada@example.com" ||
		s["customer_details"].(map[string]any)["email"] != "ada@example.com" || s["client_reference_id"] != "42" ||
		s["line_items"].(map[string]any)["data"].([]any)[0].(map[string]any)["price"].(map[string]any)["id"] != plus["id"] {
		t.Fatalf("completed session: %v", s)
	}
	trialEnd := float64(clock.AddDate(0, 0, 14).Unix())
	if sub["status"] != "trialing" || sub["customer"] != cus["id"] || sub["trial_end"] != trialEnd ||
		sub["current_period_end"] != trialEnd || sub["current_period_start"] != float64(clock.Unix()) {
		t.Fatalf("subscription: %v", sub)
	}
	sub = h.ok("GET", "/v1/subscriptions/"+sub["id"].(string), "expand[0]", "items.data.price.product",
		"expand[1]", "default_payment_method", "expand[2]", "latest_invoice")
	first := sub["items"].(map[string]any)["data"].([]any)[0].(map[string]any)
	if first["price"].(map[string]any)["product"].(map[string]any)["name"] != "Plus" || first["plan"].(map[string]any)["amount"] != float64(1200) ||
		sub["plan"].(map[string]any)["id"] != plus["id"] || sub["quantity"] != float64(1) {
		t.Fatalf("subscription items: %v", sub)
	}
	pm := sub["default_payment_method"].(map[string]any)
	inv := sub["latest_invoice"].(map[string]any)
	if pm["object"] != "payment_method" || pm["card"].(map[string]any)["last4"] != "4242" || pm["customer"] != cus["id"] {
		t.Fatalf("payment method: %v", pm)
	}
	if inv["status"] != "paid" || inv["amount_paid"] != float64(0) || inv["billing_reason"] != "subscription_create" ||
		inv["subscription"] != sub["id"] || inv["lines"].(map[string]any)["data"].([]any)[0].(map[string]any)["description"] != "Trial period for Plus" {
		t.Fatalf("invoice: %v", inv)
	}

	s2 := h.ok("POST", "/v1/checkout/sessions", "mode", "subscription", "line_items[0][price]", base["id"].(string),
		"line_items[0][quantity]", "1", "success_url", "http://app.test/ok", "customer", cus["id"].(string))
	h.takeEvents()
	h.visit(s2["url"].(string))
	events := h.takeEvents()
	sub2 := events[0]["data"].(map[string]any)["object"].(map[string]any)
	if sub2["status"] != "trialing" || sub2["trial_end"] != float64(clock.AddDate(0, 0, 7).Unix()) || sub2["customer"] != cus["id"] {
		t.Fatalf("second subscription: %v", sub2)
	}
	completed := events[len(events)-1]["data"].(map[string]any)["object"].(map[string]any)
	if completed["object"] != "checkout.session" || completed["subscription"] != sub2["id"] || completed["status"] != "complete" {
		t.Fatalf("checkout.session.completed: %v", completed)
	}
	if got := ids(h.ok("GET", "/v1/subscriptions", "customer", cus["id"].(string))); got != sub2["id"].(string)+" "+sub["id"].(string) {
		t.Fatalf("subscriptions: %s", got)
	}
	if got := ids(h.ok("GET", "/v1/invoices", "subscription", sub["id"].(string))); got != inv["id"] {
		t.Fatalf("invoices: %s", got)
	}

	h.fails(400, "", "POST", "/v1/checkout/sessions", "mode", "payment", "success_url", "http://x",
		"line_items[0][price]", plus["id"].(string), "line_items[0][quantity]", "1")
	h.fails(400, "resource_missing", "POST", "/v1/checkout/sessions", "mode", "subscription", "success_url", "http://x",
		"line_items[0][price]", "price_nope", "line_items[0][quantity]", "1")
}

func TestCheckoutPaymentCancelAndExpire(t *testing.T) {
	h := newHarness(t, t.TempDir())
	h.version = "2024-06-20"
	s := h.ok("POST", "/v1/checkout/sessions", "mode", "payment",
		"line_items[0][price_data][currency]", "usd", "line_items[0][price_data][unit_amount]", "2500",
		"line_items[0][price_data][product_data][name]", "Room", "line_items[0][quantity]", "2",
		"payment_intent_data[metadata][booking]", "b1", "success_url", "http://app.test/done?s={CHECKOUT_SESSION_ID}",
		"cancel_url", "http://app.test/cancelled")
	if s["amount_total"] != float64(5000) || s["customer_creation"] != "if_required" {
		t.Fatalf("session: %v", s)
	}
	if status, loc := h.visit(s["url"].(string) + "/cancel"); status != 303 || loc != "http://app.test/cancelled" {
		t.Fatalf("cancel: %d %s", status, loc)
	}
	if got := h.ok("GET", "/v1/checkout/sessions/"+s["id"].(string)); got["status"] != "open" {
		t.Fatalf("after cancel: %v", got)
	}
	if status, _ := h.visit(s["url"].(string) + "?card=4000"); status != 400 {
		t.Fatalf("an unknown hosted parameter was accepted: %d", status)
	}
	if status, loc := h.visit(s["url"].(string) + "?email=bob@example.com"); status != 303 || loc != "http://app.test/done?s="+s["id"].(string) {
		t.Fatalf("pay: %d %s", status, loc)
	}
	if got := strings.Join(h.eventTypes(), " "); got != "payment_intent.succeeded checkout.session.completed" {
		t.Fatalf("events: %s", got)
	}
	s = h.ok("GET", "/v1/checkout/sessions/"+s["id"].(string), "expand[0]", "payment_intent")
	pi := s["payment_intent"].(map[string]any)
	if s["payment_status"] != "paid" || s["customer"] != nil || pi["status"] != "succeeded" || pi["amount"] != float64(5000) ||
		pi["metadata"].(map[string]any)["booking"] != "b1" || s["customer_details"].(map[string]any)["email"] != "bob@example.com" {
		t.Fatalf("paid session: %v", s)
	}
	price := h.ok("GET", "/v1/prices/price_doppel00000000000001", "expand[0]", "product")
	if price["active"] != false || price["product"].(map[string]any)["name"] != "Room" {
		t.Fatalf("inline price: %v", price)
	}

	h.fails(400, "", "POST", "/v1/checkout/sessions", "mode", "payment", "line_items[0][price]", price["id"].(string),
		"line_items[0][quantity]", "1", "success_url", "http://app.test/done")
	h.fails(400, "", "POST", "/v1/checkout/sessions", "mode", "payment", "success_url", "http://x")
	other := h.ok("POST", "/v1/products", "name", "Other")
	p := h.ok("POST", "/v1/prices", "product", other["id"].(string), "currency", "usd", "unit_amount", "100")
	open := h.ok("POST", "/v1/checkout/sessions", "mode", "payment", "line_items[0][price]", p["id"].(string),
		"line_items[0][quantity]", "1", "success_url", "http://app.test/done")
	h.takeEvents()
	expired := h.ok("POST", "/v1/checkout/sessions/"+open["id"].(string)+"/expire")
	if expired["status"] != "expired" || expired["url"] != nil {
		t.Fatalf("expired: %v", expired)
	}
	h.fails(400, "", "POST", "/v1/checkout/sessions/"+open["id"].(string)+"/expire")
	if got := strings.Join(h.eventTypes(), " "); got != "checkout.session.expired" {
		t.Fatalf("events: %s", got)
	}
	if status, _ := h.visit(h.srv.URL + "/checkout/" + open["id"].(string)); status != 400 {
		t.Fatalf("an expired session was paid: %d", status)
	}
	if got := ids(h.ok("GET", "/v1/checkout/sessions", "status", "complete")); got != "cs_doppel00000000000001" {
		t.Fatalf("complete sessions: %s", got)
	}
}

func TestSubscriptionLifecycle(t *testing.T) {
	h := newHarness(t, t.TempDir())
	h.version = "2024-06-20"
	base, plus := h.seedPlans()
	cus := h.ok("POST", "/v1/customers", "email", "ada@example.com")
	cusID := cus["id"].(string)
	h.fails(400, "", "POST", "/v1/subscriptions", "customer", cusID, "items[0][price]", plus["id"].(string))
	e := h.fails(402, "card_declined", "POST", "/v1/subscriptions", "customer", cusID, "items[0][price]", plus["id"].(string),
		"default_payment_method", "pm_card_chargeDeclined")
	if e["type"] != "card_error" {
		t.Fatalf("decline: %v", e)
	}
	h.fails(400, "", "POST", "/v1/subscriptions", "customer", cusID, "items[0][price]", plus["id"].(string),
		"default_payment_method", "pm_card_visa", "payment_behavior", "default_incomplete")
	if got := h.ok("GET", "/v1/subscriptions"); len(got["data"].([]any)) != 0 {
		t.Fatalf("a failed create left a subscription: %v", got)
	}

	sub := h.ok("POST", "/v1/subscriptions", "customer", cusID, "items[0][price]", plus["id"].(string),
		"default_payment_method", "pm_card_visa", "metadata[team]", "7", "expand[0]", "latest_invoice.payment_intent")
	period := float64(clock.AddDate(0, 1, 0).Unix())
	inv := sub["latest_invoice"].(map[string]any)
	if sub["status"] != "active" || sub["current_period_end"] != period || sub["trial_end"] != nil ||
		inv["amount_paid"] != float64(1200) || inv["payment_intent"].(map[string]any)["status"] != "succeeded" ||
		inv["lines"].(map[string]any)["data"].([]any)[0].(map[string]any)["description"] != "1 × Plus (at $12.00 / month)" {
		t.Fatalf("subscription: %v", sub)
	}
	if got := strings.Join(h.eventTypes(), " "); got != "customer.subscription.created payment_intent.succeeded invoice.paid invoice.payment_succeeded" {
		t.Fatalf("events: %s", got)
	}
	h.takeEvents()
	subID := sub["id"].(string)
	item := sub["items"].(map[string]any)["data"].([]any)[0].(map[string]any)

	changed := h.ok("POST", "/v1/subscriptions/"+subID, "items[0][id]", item["id"].(string), "items[0][price]", base["id"].(string),
		"proration_behavior", "create_prorations")
	if changed["plan"].(map[string]any)["id"] != base["id"] || len(changed["items"].(map[string]any)["data"].([]any)) != 1 {
		t.Fatalf("changed: %v", changed)
	}
	h.ok("POST", "/v1/subscriptions/"+subID, "metadata[team]", "7")
	cancelling := h.ok("POST", "/v1/subscriptions/"+subID, "cancel_at_period_end", "true")
	if cancelling["cancel_at_period_end"] != true || cancelling["cancel_at"] != period || cancelling["status"] != "active" {
		t.Fatalf("cancel at period end: %v", cancelling)
	}
	canceled := h.ok("DELETE", "/v1/subscriptions/"+subID)
	if canceled["status"] != "canceled" || canceled["ended_at"] != float64(clock.Unix()) {
		t.Fatalf("canceled: %v", canceled)
	}
	h.fails(400, "", "DELETE", "/v1/subscriptions/"+subID)
	h.fails(400, "", "POST", "/v1/subscriptions/"+subID, "cancel_at_period_end", "false")
	events := h.takeEvents()
	var types []string
	for _, e := range events {
		types = append(types, e["type"].(string))
	}
	if got := strings.Join(types, " "); got != "customer.subscription.updated customer.subscription.updated customer.subscription.deleted" {
		t.Fatalf("events: %s", got)
	}
	prev := events[0]["data"].(map[string]any)["previous_attributes"].(map[string]any)
	if prev["plan"].(map[string]any)["id"] != plus["id"] || prev["items"] == nil {
		t.Fatalf("previous attributes of the price change: %v", prev)
	}
	prev = events[1]["data"].(map[string]any)["previous_attributes"].(map[string]any)
	if prev["cancel_at_period_end"] != false || len(prev) != 3 {
		t.Fatalf("previous attributes of cancel_at_period_end: %v", prev)
	}

	if got := h.ok("GET", "/v1/subscriptions"); len(got["data"].([]any)) != 0 {
		t.Fatalf("canceled subscriptions are listed only on request: %v", got)
	}
	for _, status := range []string{"all", "canceled", "ended"} {
		if got := ids(h.ok("GET", "/v1/subscriptions", "status", status)); got != subID {
			t.Fatalf("status=%s: %s", status, got)
		}
	}
	if got := ids(h.ok("GET", "/v1/subscriptions", "status", "all", "price", base["id"].(string))); got != subID {
		t.Fatalf("by price: %s", got)
	}

	h.ok("POST", "/v1/customers/"+cusID, "invoice_settings[default_payment_method]", "pm_card_mastercard")
	again := h.ok("POST", "/v1/subscriptions", "customer", cusID, "items[0][price]", plus["id"].(string), "expand[0]", "default_payment_method")
	if again["status"] != "active" || again["default_payment_method"] != nil {
		t.Fatalf("subscription paid by the customer's default: %v", again)
	}
}

func TestBillingPortal(t *testing.T) {
	h := newHarness(t, t.TempDir())
	cus := h.ok("POST", "/v1/customers", "email", "ada@example.com")
	h.fails(400, "", "POST", "/v1/billing_portal/sessions", "customer", cus["id"].(string), "return_url", "http://app.test/dashboard")
	conf := h.ok("POST", "/v1/billing_portal/configurations", "business_profile[headline]", "Manage your subscription",
		"features[subscription_update][enabled]", "true", "features[subscription_update][default_allowed_updates][0]", "price",
		"features[subscription_update][proration_behavior]", "create_prorations",
		"features[subscription_update][products][0][product]", "prod_x", "features[subscription_update][products][0][prices][0]", "price_x",
		"features[subscription_cancel][enabled]", "true", "features[subscription_cancel][mode]", "at_period_end",
		"features[payment_method_update][enabled]", "true")
	features := conf["features"].(map[string]any)
	update := features["subscription_update"].(map[string]any)
	if conf["is_default"] != true || update["enabled"] != true || update["default_allowed_updates"].([]any)[0] != "price" ||
		features["invoice_history"].(map[string]any)["enabled"] != false ||
		conf["business_profile"].(map[string]any)["headline"] != "Manage your subscription" {
		t.Fatalf("configuration: %v", conf)
	}
	if got := ids(h.ok("GET", "/v1/billing_portal/configurations")); got != conf["id"] {
		t.Fatalf("configurations: %s", got)
	}
	s := h.ok("POST", "/v1/billing_portal/sessions", "customer", cus["id"].(string), "return_url", "http://app.test/dashboard")
	if s["configuration"] != conf["id"] || s["url"] != h.srv.URL+"/billing_portal/"+s["id"].(string) {
		t.Fatalf("portal session: %v", s)
	}
	if status, loc := h.visit(s["url"].(string)); status != 303 || loc != "http://app.test/dashboard" {
		t.Fatalf("portal: %d %s", status, loc)
	}
	h.fails(400, "parameter_unknown", "POST", "/v1/billing_portal/sessions", "customer", cus["id"].(string), "flow_data[type]", "subscription_cancel")
}

func TestBillingStatePersists(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, dir)
	_, plus := h.seedPlans()
	s := h.ok("POST", "/v1/checkout/sessions", "mode", "subscription", "line_items[0][price]", plus["id"].(string),
		"line_items[0][quantity]", "1", "success_url", "http://app.test/ok")
	h.close()

	again := newHarness(t, dir)
	got := again.ok("GET", "/v1/checkout/sessions/"+s["id"].(string))
	if got["url"] != again.srv.URL+"/checkout/"+s["id"].(string) {
		t.Fatalf("url: %v", got["url"])
	}
	if status, _ := again.visit(got["url"].(string)); status != 303 {
		t.Fatalf("pay after reload: %d", status)
	}
	if p := again.ok("POST", "/v1/products", "name", "Third"); p["id"] != "prod_doppel00000000000003" {
		t.Fatalf("ids continue: %v", p)
	}
	if got := ids(again.ok("GET", "/v1/products")); got != "prod_doppel00000000000003 prod_doppel00000000000002 prod_doppel00000000000001" {
		t.Fatalf("products after reload: %s", got)
	}
	again.close()
}

func TestBillingIsDeterministic(t *testing.T) {
	flow := func() string {
		h := newHarness(t, t.TempDir())
		var out bytes.Buffer
		_, plus := h.seedPlans()
		s := h.ok("POST", "/v1/checkout/sessions", "mode", "subscription", "line_items[0][price]", plus["id"].(string),
			"line_items[0][quantity]", "1", "success_url", "http://app.test/ok", "subscription_data[metadata][a]", "b")
		h.visit(s["url"].(string))
		got := h.ok("GET", "/v1/checkout/sessions/"+s["id"].(string), "expand[0]", "subscription.latest_invoice", "expand[1]", "line_items")
		got["url"] = nil
		b, _ := json.Marshal(got)
		out.Write(b)
		for _, e := range h.takeEvents() {
			b, _ := json.Marshal(e)
			out.Write(b)
		}
		h.close()
		return strings.ReplaceAll(out.String(), h.srv.URL, "BASE")
	}
	if a, b := flow(), flow(); a != b {
		t.Fatalf("two runs differ:\n%s\n%s", a, b)
	}
}

func TestHarnessDeliversQueuedWebhooksBeforeClosing(t *testing.T) {
	var h *harness
	t.Cleanup(func() {
		h.mu.Lock()
		got := types(h.events)
		h.mu.Unlock()
		if want := "customer.subscription.created payment_intent.succeeded invoice.paid invoice.payment_succeeded"; got != want {
			t.Errorf("the app received %q, want every queued webhook: %q", got, want)
		}
	})
	h = newHarness(t, t.TempDir())
	prod := h.ok("POST", "/v1/products", "name", "Gold")
	price := h.ok("POST", "/v1/prices", "product", prod["id"].(string), "currency", "usd", "unit_amount", "500", "recurring[interval]", "month")
	cus := h.ok("POST", "/v1/customers", "email", "ada@example.com")
	h.ok("POST", "/v1/subscriptions", "customer", cus["id"].(string), "items[0][price]", price["id"].(string), "default_payment_method", "pm_card_visa")
}
