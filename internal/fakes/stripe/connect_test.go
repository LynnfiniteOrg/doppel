package stripe

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type delivered struct {
	path    string
	typ     string
	account string
	event   map[string]any
}

type connectHarness struct {
	*harness
	mu      sync.Mutex
	got     []delivered
	secrets map[string]string
}

func newConnectHarness(t *testing.T) *connectHarness {
	t.Helper()
	c := &connectHarness{harness: newHarness(t, t.TempDir()), secrets: map[string]string{
		"/webhooks/stripe": WebhookSecret, "/webhooks/connect": WebhookSecret}}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		defer c.mu.Unlock()
		if want := Sign(b, c.secrets[r.URL.Path], clock); r.Header.Get("Stripe-Signature") != want {
			t.Errorf("webhook to %s: signature %q, want %q", r.URL.Path, r.Header.Get("Stripe-Signature"), want)
		}
		var e map[string]any
		json.Unmarshal(b, &e)
		account, _ := e["account"].(string)
		c.got = append(c.got, delivered{r.URL.Path, e["type"].(string), account, e})
	}))
	t.Cleanup(app.Close)
	c.f.SetWebhookURL(app.URL+"/webhooks/stripe", nil)
	c.f.SetConnectWebhookURL(app.URL + "/webhooks/connect")
	return c
}

func (c *connectHarness) take() []string {
	c.t.Helper()
	if !c.act.WaitIdle(5 * time.Second) {
		c.t.Fatal("webhooks were not delivered")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, d := range c.got {
		out = append(out, strings.TrimSpace(d.path+" "+d.typ+" "+d.account))
	}
	c.got = nil
	return out
}

func (c *connectHarness) expectEvents(want ...string) {
	c.t.Helper()
	if got := c.take(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		c.t.Fatalf("webhooks\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func (c *connectHarness) as(headers map[string]string, method, path string, params ...string) (int, http.Header, map[string]any) {
	c.t.Helper()
	form := url.Values{}
	for i := 0; i+1 < len(params); i += 2 {
		form.Add(params[i], params[i+1])
	}
	target, body := c.srv.URL+path, io.Reader(nil)
	if method == "GET" || method == "DELETE" {
		if len(form) > 0 {
			target += "?" + form.Encode()
		}
	} else {
		body = strings.NewReader(form.Encode())
	}
	req, _ := http.NewRequest(method, target, body)
	req.Header.Set("Authorization", "Bearer sk_test_doppel")
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		c.t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, out
}

func (c *connectHarness) okAs(account, method, path string, params ...string) map[string]any {
	c.t.Helper()
	status, hdr, out := c.as(map[string]string{"Stripe-Account": account}, method, path, params...)
	if status != 200 {
		c.t.Fatalf("%s %s as %s: %d %v", method, path, account, status, out)
	}
	if hdr.Get("Stripe-Account") != account {
		c.t.Fatalf("Stripe-Account header %q, want %q", hdr.Get("Stripe-Account"), account)
	}
	return out
}

func (c *connectHarness) failsAs(account string, status int, code, method, path string, params ...string) map[string]any {
	c.t.Helper()
	got, _, out := c.as(map[string]string{"Stripe-Account": account}, method, path, params...)
	e, _ := out["error"].(map[string]any)
	if got != status || e == nil || (code != "" && e["code"] != code) {
		c.t.Fatalf("%s %s as %s: got %d %v, want %d %s", method, path, account, got, out, status, code)
	}
	return e
}

func (c *connectHarness) onboarded() string {
	c.t.Helper()
	a := c.ok("POST", "/v1/accounts", "type", "express", "country", "US", "email", "seller@example.com",
		"capabilities[card_payments][requested]", "true", "capabilities[transfers][requested]", "true")
	link := c.ok("POST", "/v1/account_links", "account", a["id"].(string), "type", "account_onboarding",
		"refresh_url", "https://market.example/reauth", "return_url", "https://market.example/return")
	if status, to := c.visit(link["url"].(string)); status != http.StatusSeeOther || to != "https://market.example/return" {
		c.t.Fatalf("onboarding: %d %s", status, to)
	}
	c.take()
	return a["id"].(string)
}

func TestConnectAccounts(t *testing.T) {
	c := newConnectHarness(t)
	a := c.ok("POST", "/v1/accounts", "type", "express", "country", "US", "email", "seller@example.com",
		"business_type", "individual", "capabilities[card_payments][requested]", "true", "capabilities[transfers][requested]", "true",
		"business_profile[url]", "https://seller.example", "business_profile[mcc]", "5734", "metadata[seller]", "7")
	id := a["id"].(string)
	if id != "acct_doppel00000000000001" || a["object"] != "account" || a["type"] != "express" || a["charges_enabled"] != false ||
		a["payouts_enabled"] != false || a["details_submitted"] != false || a["default_currency"] != "usd" || a["email"] != "seller@example.com" {
		t.Fatalf("account: %v", a)
	}
	ctl := a["controller"].(map[string]any)
	if ctl["requirement_collection"] != "stripe" || ctl["stripe_dashboard"].(map[string]any)["type"] != "express" ||
		ctl["fees"].(map[string]any)["payer"] != "application_express" || ctl["losses"].(map[string]any)["payments"] != "application" {
		t.Fatalf("controller: %v", ctl)
	}
	if caps := a["capabilities"].(map[string]any); caps["card_payments"] != "inactive" || caps["transfers"] != "inactive" || len(caps) != 2 {
		t.Fatalf("capabilities: %v", caps)
	}
	req := a["requirements"].(map[string]any)
	if len(req["currently_due"].([]any)) == 0 || req["disabled_reason"] != "requirements.past_due" {
		t.Fatalf("requirements: %v", req)
	}
	if bp := a["business_profile"].(map[string]any); bp["url"] != "https://seller.example" || bp["mcc"] != "5734" || bp["name"] != nil {
		t.Fatalf("business_profile: %v", bp)
	}
	if _, hidden := a[ownerKey]; hidden {
		t.Fatal("the fake's own fields are answered")
	}

	if got := c.ok("GET", "/v1/accounts/"+id); got["email"] != "seller@example.com" {
		t.Fatalf("retrieve: %v", got)
	}
	c.take()
	up := c.ok("POST", "/v1/accounts/"+id, "business_profile[name]", "Ada's Shop", "metadata[seller]", "")
	if up["business_profile"].(map[string]any)["name"] != "Ada's Shop" || len(up["metadata"].(map[string]any)) != 0 {
		t.Fatalf("update: %v", up)
	}
	c.expectEvents("/webhooks/connect account.updated " + id)
	std := c.ok("POST", "/v1/accounts", "country", "GB")
	if std["type"] != "standard" || std["default_currency"] != "gbp" || std["controller"].(map[string]any)["stripe_dashboard"].(map[string]any)["type"] != "full" {
		t.Fatalf("default account: %v", std)
	}
	if caps := std["capabilities"].(map[string]any); caps["card_payments"] != "inactive" || caps["transfers"] != "inactive" {
		t.Fatalf("standard capabilities: %v", caps)
	}
	byController := c.ok("POST", "/v1/accounts", "controller[stripe_dashboard][type]", "none", "controller[fees][payer]", "application",
		"controller[losses][payments]", "application", "controller[requirement_collection]", "application", "capabilities[transfers][requested]", "true")
	if byController["type"] != "none" || byController["controller"].(map[string]any)["requirement_collection"] != "application" {
		t.Fatalf("controller account: %v", byController)
	}
	upd := c.ok("POST", "/v1/account_links", "account", byController["id"].(string), "type", "account_update", "return_url", "https://x.example/r")
	if status, to := c.visit(upd["url"].(string)); status != http.StatusSeeOther || to != "https://x.example/r" {
		t.Fatalf("account_update: %d %s", status, to)
	}
	if got := c.ok("GET", "/v1/accounts/"+byController["id"].(string)); got["details_submitted"] != false {
		t.Fatalf("after account_update: %v", got)
	}
	if l := c.ok("GET", "/v1/accounts", "limit", "2"); ids(l) != byController["id"].(string)+" "+std["id"].(string) || l["has_more"] != true {
		t.Fatalf("list: %v", l)
	}

	caps := c.ok("GET", "/v1/accounts/"+id+"/capabilities")
	if ids(caps) != "card_payments transfers" {
		t.Fatalf("capabilities: %v", caps)
	}
	cp := c.ok("GET", "/v1/accounts/"+id+"/capabilities/transfers")
	if cp["object"] != "capability" || cp["account"] != id || cp["requested"] != true || cp["status"] != "inactive" {
		t.Fatalf("capability: %v", cp)
	}
	cp = c.ok("POST", "/v1/accounts/"+id+"/capabilities/us_bank_account_ach_payments", "requested", "true")
	if cp["requested"] != true || cp["status"] != "inactive" {
		t.Fatalf("requested capability: %v", cp)
	}
	c.expectEvents("/webhooks/connect capability.updated " + id)

	c.fails(400, "", "POST", "/v1/accounts", "type", "express", "controller[fees][payer]", "application")
	c.fails(400, "", "POST", "/v1/accounts", "type", "platinum")
	c.fails(400, "parameter_unknown", "POST", "/v1/accounts", "type", "custom", "capabilities[teleport_payments][requested]", "true")
	c.fails(400, "", "POST", "/v1/accounts", "type", "custom", "external_account", "btok_us")
	c.fails(400, "", "POST", "/v1/accounts", "country", "XX")
	c.fails(400, "", "GET", "/v1/accounts", "created[gte]", "1")
	c.fails(404, "", "POST", "/v1/accounts/"+id+"/external_accounts", "external_account", "btok_us")

	if del := c.ok("DELETE", "/v1/accounts/"+std["id"].(string)); del["deleted"] != true || del["id"] != std["id"] {
		t.Fatalf("delete: %v", del)
	}
	c.fails(404, "resource_missing", "GET", "/v1/accounts/"+std["id"].(string))
}

func TestConnectOnboarding(t *testing.T) {
	c := newConnectHarness(t)
	a := c.ok("POST", "/v1/accounts", "type", "express", "capabilities[card_payments][requested]", "true", "capabilities[transfers][requested]", "true")
	id := a["id"].(string)
	c.take()
	c.fails(400, "parameter_missing", "POST", "/v1/account_links", "account", id)
	c.fails(400, "", "POST", "/v1/account_links", "account", id, "type", "account_update")
	c.fails(400, "resource_missing", "POST", "/v1/account_links", "account", "acct_nope", "type", "account_onboarding")
	link := c.ok("POST", "/v1/account_links", "account", id, "type", "account_onboarding",
		"refresh_url", "https://market.example/reauth", "return_url", "https://market.example/return?seller=1")
	if link["object"] != "account_link" || link["created"] == nil || link["expires_at"] == nil || len(link) != 4 ||
		!strings.HasPrefix(link["url"].(string), c.srv.URL+"/connect/setup/acctlink_") {
		t.Fatalf("link: %v", link)
	}

	if status, to := c.visit(link["url"].(string) + "?outcome=incomplete"); status != http.StatusSeeOther || to != "https://market.example/return?seller=1" {
		t.Fatalf("incomplete: %d %s", status, to)
	}
	if got := c.ok("GET", "/v1/accounts/"+id); got["details_submitted"] != false || got["charges_enabled"] != false {
		t.Fatalf("after incomplete: %v", got)
	}
	if status, to := c.visit(link["url"].(string)); status != http.StatusSeeOther || to != "https://market.example/reauth" {
		t.Fatalf("visited again: %d %s", status, to)
	}
	c.expectEvents()

	link = c.ok("POST", "/v1/account_links", "account", id, "type", "account_onboarding",
		"refresh_url", "https://market.example/reauth", "return_url", "https://market.example/return")
	if status, to := c.visit(link["url"].(string)); status != http.StatusSeeOther || to != "https://market.example/return" {
		t.Fatalf("onboarding: %d %s", status, to)
	}
	got := c.ok("GET", "/v1/accounts/"+id)
	if got["details_submitted"] != true || got["charges_enabled"] != true || got["payouts_enabled"] != true ||
		got["capabilities"].(map[string]any)["transfers"] != "active" || len(got["requirements"].(map[string]any)["currently_due"].([]any)) != 0 ||
		got["requirements"].(map[string]any)["disabled_reason"] != nil {
		t.Fatalf("onboarded: %v", got)
	}
	c.act.WaitIdle(5 * time.Second)
	c.mu.Lock()
	updated := c.got[0].event
	c.mu.Unlock()
	c.expectEvents("/webhooks/connect account.updated "+id, "/webhooks/connect capability.updated "+id, "/webhooks/connect capability.updated "+id)
	prev := updated["data"].(map[string]any)["previous_attributes"].(map[string]any)
	if prev["charges_enabled"] != false || prev["details_submitted"] != false || prev["capabilities"] == nil {
		t.Fatalf("previous_attributes: %v", prev)
	}
	if status, to := c.visit(link["url"].(string) + "?outcome=refresh"); status != http.StatusSeeOther || to != "https://market.example/reauth" {
		t.Fatalf("refresh: %d %s", status, to)
	}

	ll := c.ok("POST", "/v1/accounts/"+id+"/login_links")
	if ll["object"] != "login_link" || ll["url"] != c.srv.URL+"/connect/express/"+id {
		t.Fatalf("login link: %v", ll)
	}
	if status, _ := c.visit(ll["url"].(string)); status != http.StatusOK {
		t.Fatalf("dashboard: %d", status)
	}
	std := c.ok("POST", "/v1/accounts", "type", "standard")
	c.fails(400, "", "POST", "/v1/accounts/"+std["id"].(string)+"/login_links")

	s := c.ok("POST", "/v1/account_sessions", "account", id, "components[account_onboarding][enabled]", "true",
		"components[payments][enabled]", "true", "components[payments][features][refund_management]", "true")
	if s["object"] != "account_session" || s["account"] != id || s["client_secret"] != "accs_doppel00000000000001_secret_doppel" ||
		s["components"].(map[string]any)["payments"].(map[string]any)["features"].(map[string]any)["refund_management"] != true {
		t.Fatalf("account session: %v", s)
	}
	c.fails(400, "parameter_missing", "POST", "/v1/account_sessions", "account", id)
	c.fails(400, "parameter_unknown", "POST", "/v1/account_sessions", "account", id, "components[teleport][enabled]", "true")
}

func TestConnectStripeAccount(t *testing.T) {
	c := newConnectHarness(t)
	a, b := c.onboarded(), c.onboarded()
	cus := c.okAs(a, "POST", "/v1/customers", "email", "buyer@example.com")
	id := cus["id"].(string)
	if got := c.okAs(a, "GET", "/v1/customers/"+id); got["email"] != "buyer@example.com" {
		t.Fatalf("own customer: %v", got)
	}
	c.failsAs(b, 404, "resource_missing", "GET", "/v1/customers/"+id)
	c.fails(404, "resource_missing", "GET", "/v1/customers/"+id)
	platform := c.ok("POST", "/v1/customers", "email", "own@example.com")
	c.failsAs(a, 404, "resource_missing", "GET", "/v1/customers/"+platform["id"].(string))
	if l := c.okAs(a, "GET", "/v1/customers"); ids(l) != id {
		t.Fatalf("a's customers: %v", l)
	}
	if l := c.ok("GET", "/v1/customers"); ids(l) != platform["id"].(string) {
		t.Fatalf("platform's customers: %v", l)
	}
	if l := c.okAs(b, "GET", "/v1/customers"); len(l["data"].([]any)) != 0 {
		t.Fatalf("b's customers: %v", l)
	}
	prod := c.ok("POST", "/v1/products", "name", "Platform plan")
	c.failsAs(a, 404, "resource_missing", "GET", "/v1/products/"+prod["id"].(string))
	if got := c.okAs(a, "GET", "/v1/account"); got["id"] != a {
		t.Fatalf("current account: %v", got)
	}

	c.failsAs("acct_nope", 403, "account_invalid", "GET", "/v1/customers")
	c.failsAs(a, 400, "", "POST", "/v1/transfers", "amount", "100", "currency", "usd", "destination", b)
	c.failsAs(a, 400, "", "POST", "/v1/accounts", "type", "express")

	key := map[string]string{"Idempotency-Key": "same-key", "Stripe-Account": a}
	if status, _, _ := c.as(key, "POST", "/v1/customers", "email", "x@example.com"); status != 200 {
		t.Fatal(status)
	}
	if status, _, out := c.as(map[string]string{"Idempotency-Key": "same-key"}, "POST", "/v1/customers", "email", "other@example.com"); status != 200 || out["email"] != "other@example.com" {
		t.Fatalf("platform with the same key: %d %v", status, out)
	}
	if status, hdr, _ := c.as(key, "POST", "/v1/customers", "email", "x@example.com"); status != 200 || hdr.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("replay: %d %v", status, hdr)
	}
	if status, _, out := c.as(key, "POST", "/v1/customers", "email", "y@example.com"); status != 400 || out["error"].(map[string]any)["type"] != "idempotency_error" {
		t.Fatalf("reuse: %d %v", status, out)
	}

	pi := c.okAs(a, "POST", "/v1/payment_intents", "amount", "2000", "currency", "usd", "customer", id,
		"payment_method", "pm_card_visa", "confirm", "true", "allowed_payment_method_types[0]", "card", "application_fee_amount", "150")
	if pi["status"] != "succeeded" || pi["application_fee_amount"] != 150.0 {
		t.Fatalf("direct charge: %v", pi)
	}
	ch := c.okAs(a, "GET", "/v1/charges/"+pi["latest_charge"].(string))
	fee := c.ok("GET", "/v1/application_fees/"+ch["application_fee"].(string))
	if fee["account"] != a || fee["amount"] != 150.0 || fee["charge"] != ch["id"] || fee["application"] != platformApplication {
		t.Fatalf("fee: %v", fee)
	}
	c.failsAs(a, 400, "", "GET", "/v1/application_fees/"+fee["id"].(string))
	c.fails(404, "", "GET", "/v1/charges/"+ch["id"].(string))
	c.expectEvents("/webhooks/connect payment_intent.succeeded "+a, "/webhooks/stripe application_fee.created")
	if bal := c.okAs(a, "GET", "/v1/balance"); bal["available"].([]any)[0].(map[string]any)["amount"] != 1850.0 {
		t.Fatalf("a's balance: %v", bal)
	}
	if bal := c.ok("GET", "/v1/balance"); bal["available"].([]any)[0].(map[string]any)["amount"] != 150.0 {
		t.Fatalf("platform's balance: %v", bal)
	}
}

func TestConnectDestinationCharges(t *testing.T) {
	c := newConnectHarness(t)
	seller := c.onboarded()
	c.fails(400, "", "POST", "/v1/payment_intents", "amount", "1000", "currency", "usd", "application_fee_amount", "100")
	c.fails(400, "resource_missing", "POST", "/v1/payment_intents", "amount", "1000", "currency", "usd", "transfer_data[destination]", "acct_nope")
	c.fails(400, "", "POST", "/v1/payment_intents", "amount", "1000", "currency", "usd", "transfer_data[destination]", seller,
		"transfer_data[amount]", "900", "application_fee_amount", "100")
	c.fails(400, "", "POST", "/v1/payment_intents", "amount", "1000", "currency", "usd", "transfer_data[destination]", seller,
		"application_fee_amount", "1001")
	pi := c.ok("POST", "/v1/payment_intents", "amount", "1000", "currency", "usd", "transfer_data[destination]", seller,
		"application_fee_amount", "100", "on_behalf_of", seller)
	if pi["transfer_data"].(map[string]any)["destination"] != seller || pi["on_behalf_of"] != seller || pi["application_fee_amount"] != 100.0 {
		t.Fatalf("intent: %v", pi)
	}
	c.fails(400, "", "POST", "/v1/payment_intents/"+pi["id"].(string), "application_fee_amount", "200")
	pi = c.ok("POST", "/v1/payment_intents/"+pi["id"].(string)+"/confirm", "payment_method", "pm_card_visa", "return_url", "http://x")
	ch := c.ok("GET", "/v1/charges/"+pi["latest_charge"].(string), "expand[0]", "transfer")
	tr := ch["transfer"].(map[string]any)
	if tr["object"] != "transfer" || tr["amount"] != 1000.0 || tr["destination"] != seller || tr["source_transaction"] != ch["id"] ||
		ch["transfer_group"] != "group_"+pi["id"].(string) || ch["application_fee_amount"] != 100.0 || ch["on_behalf_of"] != seller {
		t.Fatalf("charge: %v", ch)
	}
	c.expectEvents("/webhooks/stripe payment_intent.succeeded", "/webhooks/stripe transfer.created", "/webhooks/stripe application_fee.created")
	if bal := c.okAs(seller, "GET", "/v1/balance"); bal["available"].([]any)[0].(map[string]any)["amount"] != 900.0 {
		t.Fatalf("seller's balance: %v", bal)
	}

	c.fails(400, "", "POST", "/v1/refunds", "charge", ch["id"].(string), "reverse_transfer", "maybe")
	c.ok("POST", "/v1/refunds", "charge", ch["id"].(string), "amount", "500", "reverse_transfer", "true", "refund_application_fee", "true")
	tr = c.ok("GET", "/v1/transfers/"+tr["id"].(string))
	if tr["amount_reversed"] != 500.0 || tr["reversed"] != false || tr["reversals"].(map[string]any)["total_count"] != 1.0 {
		t.Fatalf("reversed transfer: %v", tr)
	}
	fee := c.ok("GET", "/v1/application_fees/"+ch["application_fee"].(string))
	if fee["amount_refunded"] != 50.0 || fee["refunds"].(map[string]any)["total_count"] != 1.0 {
		t.Fatalf("refunded fee: %v", fee)
	}
	c.expectEvents("/webhooks/stripe charge.refunded", "/webhooks/stripe transfer.reversed", "/webhooks/stripe application_fee.refunded")
	if bal := c.ok("GET", "/v1/balance"); bal["available"].([]any)[0].(map[string]any)["amount"] != 50.0 {
		t.Fatalf("platform's balance: %v", bal)
	}
	if bal := c.okAs(seller, "GET", "/v1/balance"); bal["available"].([]any)[0].(map[string]any)["amount"] != 450.0 {
		t.Fatalf("seller's balance after the refund: %v", bal)
	}
	plain := c.ok("POST", "/v1/payment_intents", "amount", "300", "currency", "usd", "payment_method", "pm_card_visa", "confirm", "true", "allowed_payment_method_types[0]", "card")
	c.fails(400, "", "POST", "/v1/refunds", "payment_intent", plain["id"].(string), "reverse_transfer", "true")

	s := c.ok("POST", "/v1/checkout/sessions", "mode", "payment", "success_url", "https://market.example/paid",
		"line_items[0][quantity]", "1", "line_items[0][price_data][currency]", "usd", "line_items[0][price_data][unit_amount]", "4000",
		"line_items[0][price_data][product_data][name]", "Lesson", "payment_intent_data[application_fee_amount]", "400",
		"payment_intent_data[transfer_data][destination]", seller)
	c.fails(400, "resource_missing", "POST", "/v1/checkout/sessions", "mode", "payment", "success_url", "https://x",
		"line_items[0][quantity]", "1", "line_items[0][price_data][currency]", "usd", "line_items[0][price_data][unit_amount]", "4000",
		"line_items[0][price_data][product_data][name]", "Lesson", "payment_intent_data[transfer_data][destination]", "acct_nope")
	c.take()
	if status, _ := c.visit(s["url"].(string)); status != http.StatusSeeOther {
		t.Fatalf("pay: %d", status)
	}
	s = c.ok("GET", "/v1/checkout/sessions/"+s["id"].(string), "expand[0]", "payment_intent")
	spi := s["payment_intent"].(map[string]any)
	if spi["application_fee_amount"] != 400.0 || spi["transfer_data"].(map[string]any)["destination"] != seller {
		t.Fatalf("checkout's intent: %v", spi)
	}
	c.expectEvents("/webhooks/stripe payment_intent.succeeded", "/webhooks/stripe transfer.created",
		"/webhooks/stripe application_fee.created", "/webhooks/stripe checkout.session.completed")

	ds := c.okAs(seller, "POST", "/v1/checkout/sessions", "mode", "payment", "success_url", "https://seller.example/paid",
		"line_items[0][quantity]", "1", "line_items[0][price_data][currency]", "usd", "line_items[0][price_data][unit_amount]", "1000",
		"line_items[0][price_data][product_data][name]", "Lesson", "payment_intent_data[application_fee_amount]", "50")
	c.fails(404, "", "GET", "/v1/checkout/sessions/"+ds["id"].(string))
	if status, _ := c.visit(ds["url"].(string)); status != http.StatusSeeOther {
		t.Fatalf("pay as the seller: %d", status)
	}
	if got := c.okAs(seller, "GET", "/v1/checkout/sessions/"+ds["id"].(string)); got["status"] != "complete" {
		t.Fatalf("seller's session: %v", got)
	}
	c.expectEvents("/webhooks/connect payment_intent.succeeded "+seller, "/webhooks/stripe application_fee.created",
		"/webhooks/connect checkout.session.completed "+seller)
}

func TestConnectTransfers(t *testing.T) {
	c := newConnectHarness(t)
	seller := c.onboarded()
	pending := c.ok("POST", "/v1/accounts", "type", "express", "capabilities[transfers][requested]", "true")["id"].(string)
	c.fails(400, "", "POST", "/v1/transfers", "amount", "100", "currency", "usd", "destination", pending)
	c.fails(400, "parameter_missing", "POST", "/v1/transfers", "currency", "usd", "destination", seller)
	c.fails(400, "resource_missing", "POST", "/v1/transfers", "amount", "100", "currency", "usd", "destination", "acct_nope")
	c.fails(400, "", "POST", "/v1/transfers", "amount", "100", "currency", "usd", "destination", seller, "source_type", "bank_account")
	tr := c.ok("POST", "/v1/transfers", "amount", "700", "currency", "usd", "destination", seller, "transfer_group", "ORDER_9",
		"metadata[order]", "9", "description", "Order 9")
	if tr["id"] != "tr_doppel00000000000001" || tr["amount"] != 700.0 || tr["reversed"] != false || tr["transfer_group"] != "ORDER_9" ||
		tr["reversals"].(map[string]any)["url"] != "/v1/transfers/tr_doppel00000000000001/reversals" {
		t.Fatalf("transfer: %v", tr)
	}
	id := tr["id"].(string)
	if l := c.ok("GET", "/v1/transfers", "destination", seller); ids(l) != id {
		t.Fatalf("list: %v", l)
	}
	c.ok("POST", "/v1/transfers/"+id, "metadata[order]", "10")
	c.fails(400, "", "POST", "/v1/transfers/"+id+"/reversals", "amount", "701")
	r := c.ok("POST", "/v1/transfers/"+id+"/reversals", "amount", "200", "metadata[why]", "partial")
	if r["object"] != "transfer_reversal" || r["transfer"] != id || r["amount"] != 200.0 {
		t.Fatalf("reversal: %v", r)
	}
	if got := c.ok("GET", "/v1/transfers/"+id+"/reversals/"+r["id"].(string)); got["metadata"].(map[string]any)["why"] != "partial" {
		t.Fatalf("retrieve reversal: %v", got)
	}
	c.ok("POST", "/v1/transfers/"+id+"/reversals")
	if got := c.ok("GET", "/v1/transfers/"+id); got["reversed"] != true || got["amount_reversed"] != 700.0 {
		t.Fatalf("fully reversed: %v", got)
	}
	if l := c.ok("GET", "/v1/transfers/"+id+"/reversals"); len(l["data"].([]any)) != 2 {
		t.Fatalf("reversals: %v", l)
	}
	c.fails(400, "", "POST", "/v1/transfers/"+id+"/reversals")
	c.expectEvents("/webhooks/stripe transfer.created", "/webhooks/stripe transfer.updated", "/webhooks/stripe transfer.reversed",
		"/webhooks/stripe transfer.reversed")

	pi := c.ok("POST", "/v1/payment_intents", "amount", "1000", "currency", "usd", "transfer_data[destination]", seller,
		"application_fee_amount", "100", "payment_method", "pm_card_visa", "confirm", "true", "allowed_payment_method_types[0]", "card")
	fee := c.ok("GET", "/v1/charges/"+pi["latest_charge"].(string))["application_fee"].(string)
	fr := c.ok("POST", "/v1/application_fees/"+fee+"/refunds", "amount", "30")
	if fr["object"] != "fee_refund" || fr["fee"] != fee || fr["amount"] != 30.0 {
		t.Fatalf("fee refund: %v", fr)
	}
	c.fails(400, "", "POST", "/v1/application_fees/"+fee+"/refunds", "amount", "71")
	if l := c.ok("GET", "/v1/application_fees/"+fee+"/refunds"); ids(l) != fr["id"].(string) {
		t.Fatalf("fee refunds: %v", l)
	}
	if l := c.ok("GET", "/v1/application_fees", "charge", pi["latest_charge"].(string)); ids(l) != fee {
		t.Fatalf("fees: %v", l)
	}
}

func TestConnectOAuth(t *testing.T) {
	c := newConnectHarness(t)
	authorize := c.srv.URL + "/oauth/authorize?response_type=code&client_id=ca_market&scope=read_write&state=s1" +
		"&redirect_uri=" + url.QueryEscape("https://market.example/oauth/callback") + "&stripe_user[email]=shop@example.com"
	status, to := c.visit(authorize)
	if status != http.StatusSeeOther || to != "https://market.example/oauth/callback?code=ac_doppel00000000000001&scope=read_write&state=s1" {
		t.Fatalf("authorize: %d %s", status, to)
	}
	if status, to := c.visit(authorize + "&outcome=denied"); status != http.StatusSeeOther ||
		to != "https://market.example/oauth/callback?error=access_denied&error_description=The+user+denied+your+request&state=s1" {
		t.Fatalf("denied: %d %s", status, to)
	}
	if status, _ := c.visit(c.srv.URL + "/oauth/authorize?response_type=code&client_id=ca_market"); status != 400 {
		t.Fatalf("no redirect_uri: %d", status)
	}
	tok := c.ok("POST", "/oauth/token", "grant_type", "authorization_code", "code", "ac_doppel00000000000001")
	acct := tok["stripe_user_id"].(string)
	if tok["access_token"] != oauthTokenPrefix+acct || tok["token_type"] != "bearer" || tok["scope"] != "read_write" || tok["livemode"] != false {
		t.Fatalf("token: %v", tok)
	}
	a := c.ok("GET", "/v1/accounts/"+acct)
	if a["type"] != "standard" || a["charges_enabled"] != true || a["email"] != "shop@example.com" || a["controller"].(map[string]any)["type"] != "account" {
		t.Fatalf("connected account: %v", a)
	}
	for _, bad := range [][]string{{"grant_type", "authorization_code", "code", "ac_doppel00000000000001"},
		{"grant_type", "authorization_code", "code", "ac_nope"}, {"grant_type", "password"}, {"code", "x"}} {
		status, out := c.call("POST", "/oauth/token", bad...)
		if status != 400 || out["error_description"] == nil {
			t.Fatalf("%v: %d %v", bad, status, out)
		}
		if _, isString := out["error"].(string); !isString {
			t.Fatalf("OAuth errors are strings: %v", out)
		}
	}
	if r := c.ok("POST", "/oauth/token", "grant_type", "refresh_token", "refresh_token", tok["refresh_token"].(string)); r["stripe_user_id"] != acct {
		t.Fatalf("refresh: %v", r)
	}
	token := map[string]string{"Authorization": "Bearer " + tok["access_token"].(string)}
	status, hdr, cus := c.as(token, "POST", "/v1/customers", "email", "b@example.com")
	if status != 200 || hdr.Get("Stripe-Account") != acct {
		t.Fatalf("with the access token: %d %v", status, cus)
	}
	c.okAs(acct, "GET", "/v1/customers/"+cus["id"].(string))
	c.expectEvents("/webhooks/connect account.application.authorized " + acct)

	if out := c.ok("POST", "/oauth/deauthorize", "client_id", "ca_market", "stripe_user_id", acct); out["stripe_user_id"] != acct {
		t.Fatalf("deauthorize: %v", out)
	}
	if status, _, _ := c.as(token, "GET", "/v1/customers"); status != 401 {
		t.Fatalf("revoked token: %d", status)
	}
	c.failsAs(acct, 403, "account_invalid", "GET", "/v1/customers")
	if status, out := c.call("POST", "/oauth/deauthorize", "client_id", "ca_market", "stripe_user_id", acct); status != 400 || out["error"] != "invalid_client" {
		t.Fatalf("again: %d %v", status, out)
	}
	c.act.WaitIdle(5 * time.Second)
	c.mu.Lock()
	app := c.got[0].event["data"].(map[string]any)["object"].(map[string]any)
	c.mu.Unlock()
	if app["object"] != "application" || app["id"] != "ca_market" {
		t.Fatalf("application: %v", app)
	}
	c.expectEvents("/webhooks/connect account.application.deauthorized " + acct)
}

func TestConnectWebhookEndpoints(t *testing.T) {
	c := newConnectHarness(t)
	platform := c.ok("POST", "/v1/webhook_endpoints", "url", "https://market.example/hooks/platform", "enabled_events[0]", "*")
	connect := c.ok("POST", "/v1/webhook_endpoints", "url", "https://market.example/hooks/connect", "enabled_events[0]", "account.updated",
		"enabled_events[1]", "checkout.session.completed", "connect", "true")
	if _, shown := connect["connect"]; shown {
		t.Fatalf("connect isn't part of the endpoint object: %v", connect)
	}
	c.mu.Lock()
	c.secrets["/hooks/platform"], c.secrets["/hooks/connect"] = platform["secret"].(string), connect["secret"].(string)
	c.mu.Unlock()
	seller := c.onboarded()
	link := c.ok("POST", "/v1/account_links", "account", c.ok("POST", "/v1/accounts", "type", "express")["id"].(string),
		"type", "account_onboarding", "return_url", "https://market.example/return")
	c.visit(link["url"].(string))
	c.ok("POST", "/v1/payment_intents", "amount", "500", "currency", "usd", "transfer_data[destination]", seller,
		"payment_method", "pm_card_visa", "confirm", "true", "allowed_payment_method_types[0]", "card")
	got := c.take()
	want := []string{"/hooks/connect account.updated acct_doppel00000000000002",
		"/hooks/platform payment_intent.succeeded", "/hooks/platform transfer.created"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("webhooks\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func TestConnectStateCarriesOver(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, dir)
	a := h.ok("POST", "/v1/accounts", "type", "express", "capabilities[transfers][requested]", "true")["id"].(string)
	link := h.ok("POST", "/v1/account_links", "account", a, "type", "account_onboarding", "return_url", "https://x.example/r")
	h.visit(link["url"].(string))
	req, _ := http.NewRequest("POST", h.srv.URL+"/v1/customers", strings.NewReader("email=a%40example.com"))
	req.Header.Set("Authorization", "Bearer sk_test_doppel")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Stripe-Account", a)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var cus map[string]any
	json.NewDecoder(resp.Body).Decode(&cus)
	resp.Body.Close()
	h.close()

	c := &connectHarness{harness: newHarness(t, dir)}
	if got := c.ok("GET", "/v1/accounts/"+a); got["charges_enabled"] != true {
		t.Fatalf("account after reopening: %v", got)
	}
	c.okAs(a, "GET", "/v1/customers/"+cus["id"].(string))
	c.fails(404, "", "GET", "/v1/customers/"+cus["id"].(string))
	if b := c.ok("POST", "/v1/accounts", "type", "express"); b["id"] != "acct_doppel00000000000002" {
		t.Fatalf("counter: %v", b["id"])
	}
}

func TestConnectRealHosts(t *testing.T) {
	c := newConnectHarness(t)
	send := func(host, method, path, form string) (int, map[string]any) {
		t.Helper()
		var body io.Reader
		if form != "" {
			body = strings.NewReader(form)
		}
		req, _ := http.NewRequest(method, c.srv.URL+path, body)
		req.Host = host
		req.Header.Set("Authorization", "Bearer sk_test_doppel")
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	stripeError := func(status int, out map[string]any) bool {
		e, _ := out["error"].(map[string]any)
		return status == 404 && e != nil && e["type"] == "invalid_request_error" && strings.HasPrefix(e["message"].(string), "Unrecognized request URL")
	}
	authorize := "/oauth/authorize?response_type=code&client_id=ca_m&redirect_uri=" + url.QueryEscape("https://m.example/cb")
	for _, bad := range []struct{ host, method, path string }{
		{"connect.stripe.com", "GET", "/v1/customers"},
		{"connect.stripe.com", "POST", "/oauth/revoke"},
		{"connect.stripe.com", "GET", "/checkout/cs_doppel00000000000001"},
		{"api.stripe.com", "POST", "/oauth/token"},
		{"api.stripe.com", "POST", "/oauth/deauthorize"},
		{"api.stripe.com", "GET", authorize},
	} {
		if status, out := send(bad.host, bad.method, bad.path, ""); !stripeError(status, out) {
			t.Fatalf("%s %s%s: %d %v", bad.method, bad.host, bad.path, status, out)
		}
	}
	if status, _ := send("connect.stripe.com", "GET", authorize, ""); status != http.StatusSeeOther {
		t.Fatalf("authorize on connect.stripe.com: %d", status)
	}
	if status, out := send("connect.stripe.com", "POST", "/oauth/token", "grant_type=authorization_code&code=ac_doppel00000000000001"); status != 200 || out["stripe_user_id"] == nil {
		t.Fatalf("token on connect.stripe.com: %d %v", status, out)
	}
	if status, _ := send("api.stripe.com", "GET", "/v1/accounts", ""); status != 200 {
		t.Fatalf("API on api.stripe.com: %d", status)
	}
	if status, out := c.call("POST", "/oauth/token", "grant_type", "authorization_code", "code", "ac_nope"); status != 400 || out["error"] != "invalid_grant" {
		t.Fatalf("token by the port: %d %v", status, out)
	}
}
