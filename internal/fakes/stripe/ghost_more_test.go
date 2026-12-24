package stripe

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

var ghostEvents = []string{"checkout.session.completed", "checkout.session.async_payment_succeeded",
	"checkout.session.async_payment_failed", "customer.subscription.deleted", "customer.subscription.updated",
	"customer.subscription.created", "invoice.payment_succeeded", "charge.refunded"}

func eventParams(events []string) []string {
	var out []string
	for i, e := range events {
		out = append(out, "enabled_events["+itoa(int64(i))+"]", e)
	}
	return out
}

type delivery struct {
	path, query, signature string
	event                  map[string]any
	raw                    []byte
}

func endpointApp(t *testing.T) (*httptest.Server, func() []delivery) {
	var mu sync.Mutex
	var got []delivery
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var event map[string]any
		json.Unmarshal(b, &event)
		mu.Lock()
		got = append(got, delivery{path: r.URL.Path, query: r.URL.RawQuery, signature: r.Header.Get("Stripe-Signature"), event: event, raw: b})
		mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	return srv, func() []delivery {
		mu.Lock()
		defer mu.Unlock()
		out := got
		got = nil
		return out
	}
}

func TestGhostWebhookEndpoints(t *testing.T) {
	h := ghostHarness(t, t.TempDir())
	app, deliveries := endpointApp(t)
	h.f.SetAppTarget(app.URL, nil)
	_, plus := h.seedPlans()

	created := h.ok("POST", "/v1/webhook_endpoints", append([]string{"url", "http://localhost:2368/members/webhooks/stripe/",
		"api_version", "2020-08-27"}, eventParams(ghostEvents)...)...)
	id, secret := created["id"].(string), created["secret"].(string)
	if id != "we_doppel00000000000001" || !strings.HasPrefix(secret, "whsec_") || created["status"] != "enabled" ||
		created["api_version"] != "2020-08-27" || created["url"] != "http://localhost:2368/members/webhooks/stripe/" ||
		len(created["enabled_events"].([]any)) != 8 || created["object"] != "webhook_endpoint" {
		t.Fatalf("created: %v", created)
	}
	if again := ghostHarness(t, t.TempDir()).ok("POST", "/v1/webhook_endpoints", "url", "http://x/", "enabled_events[0]", "*"); again["secret"] != secret {
		t.Fatalf("secrets differ between forks: %v %v", again["secret"], secret)
	}
	got := h.ok("GET", "/v1/webhook_endpoints/"+id)
	if _, ok := got["secret"]; ok {
		t.Fatalf("the secret is answered only on create: %v", got)
	}
	updated := h.ok("POST", "/v1/webhook_endpoints/"+id, append([]string{"url", "http://localhost:2368/members/webhooks/stripe/?ghost=1"},
		eventParams(ghostEvents)...)...)
	if updated["api_version"] != "2020-08-27" || updated["url"] != "http://localhost:2368/members/webhooks/stripe/?ghost=1" {
		t.Fatalf("updated: %v", updated)
	}
	only := h.ok("POST", "/v1/webhook_endpoints", "url", "http://elsewhere.test/hooks/all", "enabled_events[0]", "*")
	off := h.ok("POST", "/v1/webhook_endpoints", "url", "http://elsewhere.test/hooks/off", "enabled_events[0]", "*")
	h.ok("POST", "/v1/webhook_endpoints/"+off["id"].(string), "disabled", "true")
	if got := ids(h.ok("GET", "/v1/webhook_endpoints")); got != off["id"].(string)+" "+only["id"].(string)+" "+id {
		t.Fatalf("list: %s", got)
	}

	s := h.ghostCheckout(plus["id"].(string), "customer_email", "ada@example.com")
	h.visit(s["url"].(string))
	if got := h.eventTypes(); len(got) != 0 {
		t.Fatalf("webhook_path got events while endpoints are registered: %v", got)
	}
	var ghost, all []string
	for _, d := range deliveries() {
		typ := d.event["type"].(string)
		switch d.path {
		case "/members/webhooks/stripe/":
			if d.query != "ghost=1" || d.signature != Sign(d.raw, secret, clock) || d.event["api_version"] != "2020-08-27" {
				t.Fatalf("delivery to Ghost's endpoint: %+v", d)
			}
			ghost = append(ghost, typ)
		case "/hooks/all":
			if d.signature != Sign(d.raw, str(h.f.data.Objects[only["id"].(string)], hidden+"secret"), clock) {
				t.Fatalf("delivery to the * endpoint: %+v", d)
			}
			all = append(all, typ)
		default:
			t.Fatalf("delivery to %s", d.path)
		}
	}
	if got := strings.Join(ghost, " "); got != "customer.subscription.created invoice.payment_succeeded checkout.session.completed" {
		t.Fatalf("Ghost's endpoint got %s", got)
	}
	if got := strings.Join(all, " "); got != "customer.subscription.created payment_intent.succeeded invoice.paid invoice.payment_succeeded checkout.session.completed" {
		t.Fatalf("the * endpoint got %s", got)
	}

	h.fails(400, "parameter_invalid_string", "POST", "/v1/webhook_endpoints", "url", "http://x/", "enabled_events[0]", "checkout.session.completed",
		"enabled_events[1]", "checkout.session.done")
	h.fails(400, "parameter_missing", "POST", "/v1/webhook_endpoints", "url", "http://x/")
	h.fails(400, "url_invalid", "POST", "/v1/webhook_endpoints", "url", "not a url", "enabled_events[0]", "*")
	h.fails(400, "", "POST", "/v1/webhook_endpoints", "url", "http://x/", "enabled_events[0]", "*", "api_version", "2024-13-20")

	for _, e := range []string{id, only["id"].(string), off["id"].(string)} {
		if del := h.ok("DELETE", "/v1/webhook_endpoints/"+e); del["deleted"] != true || del["id"] != e {
			t.Fatalf("delete: %v", del)
		}
	}
	h.fails(404, "resource_missing", "GET", "/v1/webhook_endpoints/"+id)
	h.fails(404, "resource_missing", "POST", "/v1/webhook_endpoints/"+id, "url", "http://x/")
	h.ok("POST", "/v1/customers/"+h.ok("GET", "/v1/checkout/sessions/"+s["id"].(string))["customer"].(string))
	h.ok("DELETE", "/v1/subscriptions/"+h.ok("GET", "/v1/checkout/sessions/"+s["id"].(string))["subscription"].(string))
	if got := strings.Join(h.eventTypes(), " "); got != "customer.subscription.deleted" {
		t.Fatalf("webhook_path after the endpoints are gone: %s", got)
	}
	if got := deliveries(); len(got) != 0 {
		t.Fatalf("a deleted endpoint got %d deliveries", len(got))
	}
}

func TestGhostCoupons(t *testing.T) {
	h := ghostHarness(t, t.TempDir())
	_, plus := h.seedPlans()
	pct := h.ok("POST", "/v1/coupons", "name", "Black Friday", "duration", "repeating", "duration_in_months", "3", "percent_off", "20")
	if pct["object"] != "coupon" || pct["percent_off"] != float64(20) || pct["duration"] != "repeating" ||
		pct["duration_in_months"] != float64(3) || pct["amount_off"] != nil || pct["valid"] != true || pct["times_redeemed"] != float64(0) {
		t.Fatalf("percent coupon: %v", pct)
	}
	off := h.ok("POST", "/v1/coupons", "name", "Five off", "duration", "once", "amount_off", "500", "currency", "usd")
	if off["amount_off"] != float64(500) || off["currency"] != "usd" || off["percent_off"] != nil {
		t.Fatalf("amount coupon: %v", off)
	}
	if got := h.ok("GET", "/v1/coupons/"+pct["id"].(string)); got["name"] != "Black Friday" {
		t.Fatalf("retrieve: %v", got)
	}
	h.fails(400, "", "POST", "/v1/coupons", "duration", "once", "percent_off", "10", "amount_off", "100", "currency", "usd")
	h.fails(400, "parameter_missing", "POST", "/v1/coupons", "duration", "once", "amount_off", "100")
	h.fails(400, "parameter_missing", "POST", "/v1/coupons", "duration", "repeating", "percent_off", "10")
	h.fails(400, "", "POST", "/v1/coupons", "duration", "once", "percent_off", "120")
	h.fails(400, "parameter_unknown", "POST", "/v1/coupons", "duration", "once", "percent_off", "10", "applies_to[products][0]", "prod_x")

	s := h.ok("POST", "/v1/checkout/sessions", "payment_method_types[0]", "card", "managed_payments[enabled]", "false",
		"success_url", "http://ghost.test/?stripe=success", "cancel_url", "http://ghost.test/?stripe=cancel",
		"automatic_tax[enabled]", "false", "metadata[offer]", "offer1", "discounts[0][coupon]", pct["id"].(string),
		"subscription_data[trial_from_plan]", "true", "subscription_data[items][0][plan]", plus["id"].(string),
		"customer_email", "ada@example.com")
	if s["amount_subtotal"] != float64(1200) || s["amount_total"] != float64(960) ||
		s["total_details"].(map[string]any)["amount_discount"] != float64(240) {
		t.Fatalf("session: %v", s)
	}
	item := h.ok("GET", "/v1/checkout/sessions/"+s["id"].(string)+"/line_items")["data"].([]any)[0].(map[string]any)
	if item["amount_discount"] != float64(240) || item["amount_total"] != float64(960) {
		t.Fatalf("line item: %v", item)
	}
	h.visit(s["url"].(string))
	events := h.takeEvents()
	sub := dataObject(events[0])
	d := sub["discount"].(map[string]any)
	if d["object"] != "discount" || d["coupon"].(map[string]any)["id"] != pct["id"] || d["subscription"] != sub["id"] ||
		d["start"] != float64(clock.Unix()) || d["end"] != float64(clock.AddDate(0, 3, 0).Unix()) {
		t.Fatalf("discount: %v", d)
	}
	inv := h.ok("GET", "/v1/invoices/"+sub["latest_invoice"].(string))
	if inv["subtotal"] != float64(1200) || inv["total"] != float64(960) || inv["amount_paid"] != float64(960) ||
		inv["total_discount_amounts"].([]any)[0].(map[string]any)["amount"] != float64(240) {
		t.Fatalf("invoice: %v", inv)
	}
	if pi := h.ok("GET", "/v1/payment_intents/"+inv["payment_intent"].(string)); pi["amount"] != float64(960) {
		t.Fatalf("payment: %v", pi)
	}
	if got := h.ok("GET", "/v1/coupons/"+pct["id"].(string)); got["times_redeemed"] != float64(1) {
		t.Fatalf("redeemed: %v", got)
	}

	prod := h.ok("POST", "/v1/products", "name", "Support")
	price := h.ok("POST", "/v1/prices", "product", prod["id"].(string), "currency", "usd", "unit_amount", "1500")
	s = h.ok("POST", "/v1/checkout/sessions", "mode", "payment", "success_url", "http://x", "line_items[0][price]", price["id"].(string),
		"line_items[0][quantity]", "1", "discounts[0][coupon]", off["id"].(string))
	if s["amount_total"] != float64(1000) {
		t.Fatalf("payment session: %v", s)
	}
	eur := h.ok("POST", "/v1/coupons", "duration", "once", "amount_off", "100", "currency", "eur")
	h.fails(400, "", "POST", "/v1/checkout/sessions", "mode", "payment", "success_url", "http://x", "line_items[0][price]", price["id"].(string),
		"line_items[0][quantity]", "1", "discounts[0][coupon]", eur["id"].(string))

	if del := h.ok("DELETE", "/v1/coupons/"+off["id"].(string)); del["deleted"] != true {
		t.Fatalf("delete: %v", del)
	}
	h.fails(404, "resource_missing", "GET", "/v1/coupons/"+off["id"].(string))
	h.fails(400, "resource_missing", "POST", "/v1/checkout/sessions", "mode", "payment", "success_url", "http://x",
		"line_items[0][price]", price["id"].(string), "line_items[0][quantity]", "1", "discounts[0][coupon]", off["id"].(string))
}

func TestGhostCustomerSearch(t *testing.T) {
	h := ghostHarness(t, t.TempDir())
	_, plus := h.seedPlans()
	ada := h.ok("POST", "/v1/customers", "email", "ada@example.com", "name", "Ada King Lovelace", "metadata[member]", "1")
	bob := h.ok("POST", "/v1/customers", "email", "bob@example.com", "name", "Bob")
	h.ok("POST", "/v1/subscriptions", "customer", ada["id"].(string), "items[0][price]", plus["id"].(string), "default_payment_method", "pm_card_visa")
	a, b := ada["id"].(string), bob["id"].(string)

	res := h.ok("GET", "/v1/customers/search", "query", `email:"ada@example.com"`, "limit", "10", "expand[0]", "data.subscriptions")
	if res["object"] != "search_result" || res["url"] != "/v1/customers/search" || res["has_more"] != false || res["next_page"] != nil ||
		ids(res) != a {
		t.Fatalf("search: %v", res)
	}
	subs := res["data"].([]any)[0].(map[string]any)["subscriptions"].(map[string]any)
	if subs["object"] != "list" || len(subs["data"].([]any)) != 1 || subs["data"].([]any)[0].(map[string]any)["current_period_end"] == nil {
		t.Fatalf("expanded subscriptions: %v", subs)
	}
	for q, want := range map[string]string{
		`email:'ADA@example.com'`:                            a,
		`email~"example"`:                                    b + " " + a,
		`name:"king lovelace"`:                               a,
		`name:"lovelace king"`:                               "",
		`-email:"ada@example.com"`:                           b,
		`metadata["member"]:"1"`:                             a,
		`-metadata["member"]:null`:                           a,
		`phone:null`:                                         b + " " + a,
		`created>=` + itoa(clock.Unix()):                     b + " " + a,
		`created<` + itoa(clock.Unix()):                      "",
		`email:"ada@example.com" OR email:"bob@example.com"`: b + " " + a,
		`email~"exa" and name:"bob"`:                         b,
		`email~"exa" name:"bob"`:                             b,
		`email:"x\"y@example.com"`:                           "",
	} {
		if got := ids(h.ok("GET", "/v1/customers/search", "query", q)); got != want {
			t.Errorf("%s: %q, want %q", q, got, want)
		}
	}
	for _, q := range []string{`email:ada@example.com`, `email~"ad"`, `foo:"x"`, `description:"x"`, `created~"1"`,
		`email:"a" AND name:"b" OR phone:"c"`, `email:"a" AND`, `email:"a"name:"b"`, `metadata["member"]~"one"`,
		strings.Repeat(`email:"a" `, 11)} {
		e := h.fails(400, "", "GET", "/v1/customers/search", "query", q)
		if e["param"] != "query" || e["type"] != "invalid_request_error" {
			t.Errorf("%s: %v", q, e)
		}
	}
	h.fails(400, "parameter_missing", "GET", "/v1/customers/search")
	first := h.ok("GET", "/v1/customers/search", "query", `email~"example"`, "limit", "1")
	if ids(first) != b || first["has_more"] != true || first["next_page"] == nil {
		t.Fatalf("first page: %v", first)
	}
	second := h.ok("GET", "/v1/customers/search", "query", `email~"example"`, "limit", "1", "page", first["next_page"].(string))
	if ids(second) != a || second["has_more"] != false {
		t.Fatalf("second page: %v", second)
	}
	h.fails(400, "", "GET", "/v1/customers/search", "query", `email~"example"`, "page", "nope")
}

func TestGhostSubscriptionUpdates(t *testing.T) {
	h := ghostHarness(t, t.TempDir())
	base, plus := h.seedPlans()
	cus := h.ok("POST", "/v1/customers", "email", "ada@example.com")
	cusID := cus["id"].(string)
	sub := h.ok("POST", "/v1/subscriptions", "customer", cusID, "items[0][price]", plus["id"].(string), "default_payment_method", "pm_card_visa")
	subID := sub["id"].(string)
	itemID := sub["items"].(map[string]any)["data"].([]any)[0].(map[string]any)["id"].(string)
	h.takeEvents()

	got := h.ok("POST", "/v1/subscriptions/"+subID, "cancel_at_period_end", "true", "metadata[cancellation_reason]", "Too expensive")
	if got["cancel_at_period_end"] != true || got["metadata"].(map[string]any)["cancellation_reason"] != "Too expensive" {
		t.Fatalf("cancel at period end: %v", got)
	}
	got = h.ok("POST", "/v1/subscriptions/"+subID, "cancel_at_period_end", "false", "metadata[cancellation_reason]", "")
	if _, ok := got["metadata"].(map[string]any)["cancellation_reason"]; ok || got["cancel_at_period_end"] != false || got["cancel_at"] != nil {
		t.Fatalf("continue: %v", got)
	}
	h.takeEvents()

	got = h.ok("POST", "/v1/subscriptions/"+subID, "proration_behavior", "always_invoice", "items[0][id]", itemID,
		"items[0][price]", base["id"].(string), "cancel_at_period_end", "false", "metadata[cancellation_reason]", "")
	inv := h.ok("GET", "/v1/invoices/"+got["latest_invoice"].(string))
	lines := inv["lines"].(map[string]any)["data"].([]any)
	if got["plan"].(map[string]any)["id"] != base["id"] || inv["billing_reason"] != "subscription_update" || inv["total"] != float64(-400) ||
		inv["amount_due"] != float64(0) || len(lines) != 2 || lines[0].(map[string]any)["amount"] != float64(-1200) ||
		lines[1].(map[string]any)["amount"] != float64(800) || lines[0].(map[string]any)["proration"] != true ||
		lines[0].(map[string]any)["description"] != "Unused time on 1 × Plus after 05 Jan 2026" {
		t.Fatalf("proration invoice: %v", inv)
	}
	if c := h.ok("GET", "/v1/customers/"+cusID); c["balance"] != float64(-400) {
		t.Fatalf("credit balance: %v", c)
	}
	if got := types(h.takeEvents()); got != "customer.subscription.updated invoice.paid invoice.payment_succeeded" {
		t.Fatalf("events: %s", got)
	}
	got = h.ok("POST", "/v1/subscriptions/"+subID, "proration_behavior", "always_invoice", "items[0][id]", itemID, "items[0][price]", plus["id"].(string))
	if inv := h.ok("GET", "/v1/invoices/"+got["latest_invoice"].(string)); inv["amount_paid"] != float64(400) || inv["payment_intent"] == nil {
		t.Fatalf("upgrade invoice: %v", inv)
	}
	if got := types(h.takeEvents()); got != "customer.subscription.updated payment_intent.succeeded invoice.paid invoice.payment_succeeded" {
		t.Fatalf("events: %s", got)
	}

	coupon := h.ok("POST", "/v1/coupons", "duration", "forever", "percent_off", "50")
	got = h.ok("POST", "/v1/subscriptions/"+subID, "coupon", coupon["id"].(string))
	if d := got["discount"].(map[string]any); d["coupon"].(map[string]any)["id"] != coupon["id"] || d["end"] != nil {
		t.Fatalf("coupon: %v", got)
	}
	got = h.ok("POST", "/v1/subscriptions/"+subID, "coupon", "")
	if got["discount"] != nil {
		t.Fatalf("removed coupon: %v", got)
	}
	h.fails(400, "resource_missing", "POST", "/v1/subscriptions/"+subID, "coupon", "nope")
	h.takeEvents()

	trial := h.ok("POST", "/v1/subscriptions", "customer", cusID, "items[0][price]", base["id"].(string), "trial_period_days", "14",
		"default_payment_method", "pm_card_visa")
	h.takeEvents()
	moved := h.ok("POST", "/v1/subscriptions/"+trial["id"].(string), "trial_end", itoa(clock.AddDate(0, 0, 30).Unix()))
	if moved["status"] != "trialing" || moved["trial_end"] != float64(clock.AddDate(0, 0, 30).Unix()) ||
		moved["current_period_end"] != moved["trial_end"] {
		t.Fatalf("moved trial: %v", moved)
	}
	ended := h.ok("POST", "/v1/subscriptions/"+trial["id"].(string), "trial_end", "now")
	if ended["status"] != "active" || ended["trial_end"] != float64(clock.Unix()) ||
		ended["current_period_end"] != float64(clock.AddDate(0, 1, 0).Unix()) {
		t.Fatalf("ended trial: %v", ended)
	}
	if inv := h.ok("GET", "/v1/invoices/"+ended["latest_invoice"].(string)); inv["amount_paid"] != float64(800) || inv["billing_reason"] != "subscription_update" {
		t.Fatalf("first paid invoice: %v", inv)
	}
	events := h.takeEvents()
	if got := types(events); got != "customer.subscription.updated customer.subscription.updated payment_intent.succeeded invoice.paid invoice.payment_succeeded" {
		t.Fatalf("events: %s", got)
	}
	if prev := events[1]["data"].(map[string]any)["previous_attributes"].(map[string]any); prev["status"] != "trialing" {
		t.Fatalf("previous attributes: %v", prev)
	}
	h.fails(400, "", "POST", "/v1/subscriptions/"+trial["id"].(string), "trial_end", "now")
	h.fails(400, "", "POST", "/v1/subscriptions/"+subID, "trial_end", "1")
	if del := h.ok("DELETE", "/v1/subscriptions/"+subID); del["status"] != "canceled" {
		t.Fatalf("cancel: %v", del)
	}
	if got := types(h.takeEvents()); got != "customer.subscription.deleted" {
		t.Fatalf("events: %s", got)
	}
}

func TestGhostChargeRefunded(t *testing.T) {
	h := ghostHarness(t, t.TempDir())
	pi := h.ok("POST", "/v1/payment_intents", "amount", "5000", "currency", "usd", "confirm", "true", "allowed_payment_method_types[0]", "card", "payment_method", "pm_card_visa")
	h.takeEvents()
	h.ok("POST", "/v1/refunds", "payment_intent", pi["id"].(string))
	events := h.takeEvents()
	if types(events) != "charge.refunded" {
		t.Fatalf("events: %s", types(events))
	}
	if charge := dataObject(events[0]); charge["object"] != "charge" || charge["payment_intent"] != pi["id"] || charge["refunded"] != true {
		t.Fatalf("charge: %v", charge)
	}
}

func TestAcceptedParamsAreHonored(t *testing.T) {
	h := ghostHarness(t, t.TempDir())
	_, plus := h.seedPlans()
	s := h.ok("POST", "/v1/checkout/sessions", "mode", "payment", "success_url", "http://x",
		"line_items[0][price_data][currency]", "usd", "line_items[0][price_data][unit_amount]", "100",
		"line_items[0][price_data][product_data][name]", "Pin", "line_items[0][quantity]", "1",
		"payment_intent_data[receipt_email]", "ada@example.com", "payment_intent_data[statement_descriptor]", "DOPPEL PIN")
	h.visit(s["url"].(string))
	pi := h.ok("GET", "/v1/checkout/sessions/"+s["id"].(string), "expand[0]", "payment_intent")["payment_intent"].(map[string]any)
	if pi["receipt_email"] != "ada@example.com" || pi["statement_descriptor"] != "DOPPEL PIN" {
		t.Fatalf("payment intent: %v", pi)
	}
	cus := h.ok("POST", "/v1/customers", "email", "ada@example.com")
	h.fails(400, "", "POST", "/v1/subscriptions", "customer", cus["id"].(string), "items[0][price]", plus["id"].(string),
		"default_payment_method", "pm_card_visa", "currency", "eur")
	h.ok("POST", "/v1/subscriptions", "customer", cus["id"].(string), "items[0][price]", plus["id"].(string),
		"default_payment_method", "pm_card_visa", "currency", "USD")
}

func TestGhostSubscriptionNewInterval(t *testing.T) {
	h := ghostHarness(t, t.TempDir())
	prod := h.ok("POST", "/v1/products", "name", "Gold")
	monthly := h.ok("POST", "/v1/prices", "product", prod["id"].(string), "currency", "usd", "unit_amount", "500", "recurring[interval]", "month")
	yearly := h.ok("POST", "/v1/prices", "product", prod["id"].(string), "currency", "usd", "unit_amount", "5000", "recurring[interval]", "year")
	cus := h.ok("POST", "/v1/customers", "email", "ada@example.com")
	sub := h.ok("POST", "/v1/subscriptions", "customer", cus["id"].(string), "items[0][price]", monthly["id"].(string), "default_payment_method", "pm_card_visa")
	item := sub["items"].(map[string]any)["data"].([]any)[0].(map[string]any)["id"].(string)
	h.takeEvents()
	got := h.ok("POST", "/v1/subscriptions/"+sub["id"].(string), "proration_behavior", "always_invoice", "items[0][id]", item,
		"items[0][price]", yearly["id"].(string), "cancel_at_period_end", "false", "metadata[cancellation_reason]", "")
	inv := h.ok("GET", "/v1/invoices/"+got["latest_invoice"].(string))
	lines := inv["lines"].(map[string]any)["data"].([]any)
	if got["current_period_end"] != float64(clock.AddDate(1, 0, 0).Unix()) || got["billing_cycle_anchor"] != float64(clock.Unix()) ||
		inv["amount_paid"] != float64(4500) || len(lines) != 2 || lines[0].(map[string]any)["amount"] != float64(-500) ||
		lines[1].(map[string]any)["description"] != "1 × Gold (at $50.00 / year)" || lines[1].(map[string]any)["proration"] != false {
		t.Fatalf("new interval: %v %v", got, inv)
	}
	if got := types(h.takeEvents()); got != "customer.subscription.updated payment_intent.succeeded invoice.paid invoice.payment_succeeded" {
		t.Fatalf("events: %s", got)
	}
	got = h.ok("POST", "/v1/subscriptions/"+sub["id"].(string), "proration_behavior", "none", "items[0][id]", item, "items[0][price]", monthly["id"].(string))
	if inv := h.ok("GET", "/v1/invoices/"+got["latest_invoice"].(string)); inv["amount_paid"] != float64(500) {
		t.Fatalf("back to monthly: %v", inv)
	}
	h.fails(400, "", "POST", "/v1/subscriptions/"+sub["id"].(string), "items[0][price]", yearly["id"].(string))
}
