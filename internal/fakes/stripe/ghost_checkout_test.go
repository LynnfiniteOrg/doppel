package stripe

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func (h *harness) callKeyed(key, method, path string, params ...string) (int, http.Header, map[string]any) {
	h.t.Helper()
	form := url.Values{}
	for i := 0; i+1 < len(params); i += 2 {
		form.Add(params[i], params[i+1])
	}
	req, _ := http.NewRequest(method, h.srv.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Stripe-Version", h.version)
	req.Header.Set("Authorization", "Bearer sk_test_doppel")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Idempotency-Key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		h.t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, out
}

func types(events []map[string]any) string {
	var out []string
	for _, e := range events {
		out = append(out, e["type"].(string))
	}
	return strings.Join(out, " ")
}

func dataObject(e map[string]any) map[string]any {
	return e["data"].(map[string]any)["object"].(map[string]any)
}

func TestGhostCheckoutLegacySubscription(t *testing.T) {
	h := ghostHarness(t, t.TempDir())
	base, plus := h.seedPlans()
	s := h.ghostCheckout(base["id"].(string), "customer_email", "ada@example.com")
	if s["mode"] != "subscription" || s["amount_total"] != float64(800) || s["currency"] != "usd" || s["status"] != "open" ||
		s["customer_email"] != "ada@example.com" || s["allow_promotion_codes"] != false ||
		s["automatic_tax"].(map[string]any)["enabled"] != false || s["payment_method_types"].([]any)[0] != "card" ||
		s["metadata"].(map[string]any)["newsletters"] != "[]" {
		t.Fatalf("session: %v", s)
	}
	branding := s["branding_settings"].(map[string]any)
	if branding["display_name"] != accountDisplayName || branding["font_family"] != "default" || branding["border_style"] != "rounded" {
		t.Fatalf("branding: %v", branding)
	}
	items := h.ok("GET", "/v1/checkout/sessions/"+s["id"].(string)+"/line_items")
	if item := items["data"].([]any)[0].(map[string]any); item["price"].(map[string]any)["id"] != base["id"] || item["quantity"] != float64(1) {
		t.Fatalf("line items: %v", items)
	}
	h.visit(s["url"].(string))
	events := h.takeEvents()
	if got := types(events); got != "customer.subscription.created invoice.paid invoice.payment_succeeded checkout.session.completed" {
		t.Fatalf("events: %s", got)
	}
	sub := dataObject(events[0])
	md := sub["metadata"].(map[string]any)
	if sub["status"] != "trialing" || sub["trial_end"] != float64(clock.AddDate(0, 0, 7).Unix()) ||
		md["attribution_type"] != "url" || md["referrer_source"] != "Direct" || len(md) != 2 {
		t.Fatalf("subscription: %v", sub)
	}
	completed := dataObject(events[3])
	if completed["mode"] != "subscription" || completed["subscription"] != sub["id"] || completed["customer"] != sub["customer"] {
		t.Fatalf("completed: %v", completed)
	}

	s = h.ok("POST", "/v1/checkout/sessions", "subscription_data[items][0][plan]", base["id"].(string),
		"subscription_data[trial_period_days]", "30", "success_url", "http://ghost.test/ok", "customer", sub["customer"].(string))
	h.visit(s["url"].(string))
	if sub := dataObject(h.takeEvents()[0]); sub["trial_end"] != float64(clock.AddDate(0, 0, 30).Unix()) {
		t.Fatalf("trial_period_days: %v", sub)
	}
	s = h.ok("POST", "/v1/checkout/sessions", "subscription_data[items][0][plan]", base["id"].(string),
		"subscription_data[trial_from_plan]", "false", "success_url", "http://ghost.test/ok", "customer", sub["customer"].(string))
	h.visit(s["url"].(string))
	if sub := dataObject(h.takeEvents()[0]); sub["status"] != "active" || sub["trial_end"] != nil {
		t.Fatalf("trial_from_plan=false: %v", sub)
	}

	plan := plus["id"].(string)
	for _, c := range []struct {
		param, code string
		extra       []string
	}{
		{"automatic_tax[enabled]", "", []string{"automatic_tax[enabled]", "true"}},
		{"managed_payments[enabled]", "", []string{"managed_payments[enabled]", "true"}},
		{"line_items", "", []string{"line_items[0][price]", plan, "line_items[0][quantity]", "1"}},
		{"subscription_data[trial_from_plan]", "", []string{"subscription_data[trial_from_plan]", "true", "subscription_data[trial_period_days]", "3"}},
		{"subscription_data[items][1][plan]", "resource_missing", []string{"subscription_data[items][1][plan]", "price_nope"}},
		{"subscription_data[items][0][price]", "parameter_unknown", []string{"subscription_data[items][0][price]", plan}},
		{"branding_settings[font_family]", "parameter_invalid_string", []string{"branding_settings[font_family]", "comic_sans"}},
		{"branding_settings[button_color]", "parameter_invalid_string", []string{"branding_settings[button_color]", "blue"}},
		{"branding_settings[logo][type]", "", []string{"branding_settings[logo][type]", "file", "branding_settings[logo][file]", "file_1"}},
		{"shipping_address_collection[allowed_countries][1]", "parameter_invalid_string",
			[]string{"shipping_address_collection[allowed_countries][0]", "GB", "shipping_address_collection[allowed_countries][1]", "XX"}},
		{"phone_number_collection[enabled]", "", []string{"phone_number_collection[enabled]", "maybe"}},
		{"customer_update", "", []string{"customer_update[name]", "auto"}},
		{"expires_at", "", []string{"expires_at", "1"}},
		{"discounts[0][coupon]", "resource_missing", []string{"discounts[0][coupon]", "nope"}},
		{"discounts", "", []string{"discounts[0][coupon]", "nope", "allow_promotion_codes", "true"}},
		{"payment_method_types[0]", "", []string{"payment_method_types[0]", "us_bank_account"}},
	} {
		params := append([]string{"subscription_data[items][0][plan]", plan, "success_url", "http://ghost.test/ok",
			"customer_email", "x@example.com"}, c.extra...)
		e := h.fails(400, c.code, "POST", "/v1/checkout/sessions", params...)
		if e["param"] != c.param {
			t.Errorf("%s: %v", c.param, e)
		}
	}
	h.fails(400, "", "POST", "/v1/checkout/sessions", "success_url", "http://ghost.test/ok", "line_items[0][price]", plan,
		"line_items[0][quantity]", "1")
}

func TestGhostCheckoutCollection(t *testing.T) {
	h := ghostHarness(t, t.TempDir())
	_, plus := h.seedPlans()
	cus := h.ok("POST", "/v1/customers", "email", "ada@example.com")
	expires := clock.Unix() + 3600
	s := h.ghostCheckout(plus["id"].(string), "customer", cus["id"].(string),
		"branding_settings[button_color]", "#FF5500", "branding_settings[background_color]", "#ffffff",
		"branding_settings[border_style]", "pill", "branding_settings[font_family]", "inter",
		"shipping_address_collection[allowed_countries][0]", "GB", "shipping_address_collection[allowed_countries][1]", "US",
		"phone_number_collection[enabled]", "true", "tax_id_collection[enabled]", "true",
		"customer_update[address]", "auto", "customer_update[name]", "auto", "customer_update[shipping]", "auto",
		"expires_at", itoa(expires))
	branding := s["branding_settings"].(map[string]any)
	if branding["button_color"] != "#ff5500" || branding["border_style"] != "pill" || branding["font_family"] != "inter" ||
		branding["display_name"] != accountDisplayName || s["expires_at"] != float64(expires) ||
		s["phone_number_collection"].(map[string]any)["enabled"] != true ||
		s["tax_id_collection"].(map[string]any)["enabled"] != true ||
		s["shipping_address_collection"].(map[string]any)["allowed_countries"].([]any)[1] != "US" ||
		s["customer_update"].(map[string]any)["shipping"] != "auto" {
		t.Fatalf("session: %v", s)
	}
	e := h.fails(400, "", "POST", "/v1/checkout/sessions", "subscription_data[items][0][plan]", plus["id"].(string),
		"success_url", "http://x", "customer", cus["id"].(string), "tax_id_collection[enabled]", "true")
	if e["param"] != "tax_id_collection[enabled]" {
		t.Fatalf("tax ids: %v", e)
	}
	if status, _ := h.visit(s["url"].(string) + "?custom_fields[nope]=1"); status != 400 {
		t.Fatalf("an unknown custom field was accepted: %d", status)
	}
	if status, _ := h.visit(s["url"].(string) + "?name=Ada%20Lovelace&phone=%2B442071838750"); status != 303 {
		t.Fatalf("pay: %d", status)
	}
	got := h.ok("GET", "/v1/checkout/sessions/"+s["id"].(string))
	details := got["customer_details"].(map[string]any)
	shipping := got["shipping"].(map[string]any)
	if details["phone"] != "+442071838750" || details["name"] != "Ada Lovelace" || shipping["name"] != "Ada Lovelace" ||
		shipping["address"].(map[string]any)["country"] != "US" ||
		got["shipping_details"] != nil || got["collected_information"] != nil {
		t.Fatalf("collected: %v", got)
	}
	if _, later := h.callAs("2024-06-20", "GET", "/v1/checkout/sessions/"+s["id"].(string)); later["shipping"] != nil ||
		later["shipping_details"].(map[string]any)["name"] != "Ada Lovelace" {
		t.Fatalf("collected, in 2024-06-20: %v", later)
	}
	if _, newest := h.callAs(latestVersion().shape, "GET", "/v1/checkout/sessions/"+s["id"].(string)); newest["shipping_details"] != nil ||
		newest["collected_information"].(map[string]any)["shipping_details"].(map[string]any)["address"] == nil {
		t.Fatalf("collected, in the newest version: %v", newest)
	}
	c := h.ok("GET", "/v1/customers/"+cus["id"].(string))
	if c["name"] != "Ada Lovelace" || c["shipping"].(map[string]any)["name"] != "Ada Lovelace" {
		t.Fatalf("customer_update: %v", c)
	}
	s = h.ghostCheckout(plus["id"].(string), "customer_email", "bob@example.com")
	if status, _ := h.visit(s["url"].(string) + "?phone=1"); status != 400 {
		t.Fatalf("a phone was accepted: %d", status)
	}
	s = h.ghostCheckout(plus["id"].(string), "customer_email", "bob@example.com", "phone_number_collection[enabled]", "true")
	h.visit(s["url"].(string))
	if got := h.ok("GET", "/v1/checkout/sessions/"+s["id"].(string)); got["customer_details"].(map[string]any)["phone"] != testPhone {
		t.Fatalf("test phone: %v", got)
	}
}

func TestCheckoutCustomFieldKey(t *testing.T) {
	for _, tc := range []struct {
		key string
		ok  bool
	}{
		{strings.Repeat("aA_0", 50), true},
		{strings.Repeat("a", 201), false},
		{"bad-key", false},
		{"café", false},
		{"", false},
	} {
		_, err := customFields([]any{map[string]any{
			"key": tc.key, "type": "text", "label": map[string]any{"type": "custom", "custom": "Message"},
		}})
		if (err == nil) != tc.ok {
			t.Errorf("key %q: err = %v, want valid = %v", tc.key, err, tc.ok)
		}
	}
}

func TestGhostCheckoutDonation(t *testing.T) {
	h := ghostHarness(t, t.TempDir())
	prod := h.ok("POST", "/v1/products", "name", "Support Ghost")
	price := h.ok("POST", "/v1/prices", "product", prod["id"].(string), "currency", "usd", "unit_amount", "500", "nickname", "Donation")
	s := h.ok("POST", "/v1/checkout/sessions", "mode", "payment", "managed_payments[enabled]", "false",
		"success_url", "http://ghost.test/?donation=true", "cancel_url", "http://ghost.test/?donation=false",
		"automatic_tax[enabled]", "false", "metadata[attribution_url]", "/", "metadata[ghost_donation]", "true",
		"customer_email", "ada@example.com", "submit_type", "pay", "invoice_creation[enabled]", "true",
		"invoice_creation[invoice_data][metadata][attribution_url]", "/", "invoice_creation[invoice_data][metadata][ghost_donation]", "true",
		"line_items[0][price]", price["id"].(string), "line_items[0][quantity]", "1",
		"custom_fields[0][key]", "donation_message", "custom_fields[0][label][type]", "custom",
		"custom_fields[0][label][custom]", "Add a personal note", "custom_fields[0][type]", "text", "custom_fields[0][optional]", "true")
	field := s["custom_fields"].([]any)[0].(map[string]any)
	if s["submit_type"] != "pay" || s["invoice_creation"].(map[string]any)["enabled"] != true || field["key"] != "donation_message" ||
		field["optional"] != true || field["label"].(map[string]any)["custom"] != "Add a personal note" ||
		field["text"].(map[string]any)["value"] != nil {
		t.Fatalf("session: %v", s)
	}
	if status, _ := h.visit(s["url"].(string) + "?custom_fields[donation_message]=Thank%20you&name=Ada"); status != 303 {
		t.Fatalf("pay: %d", status)
	}
	events := h.takeEvents()
	if got := types(events); got != "payment_intent.succeeded checkout.session.completed invoice.paid invoice.payment_succeeded" {
		t.Fatalf("events: %s", got)
	}
	done := dataObject(events[1])
	field = done["custom_fields"].([]any)[0].(map[string]any)
	inv := dataObject(events[3])
	if done["amount_total"] != float64(500) || done["payment_status"] != "paid" || done["customer"] == nil ||
		field["text"].(map[string]any)["value"] != "Thank you" || done["customer_details"].(map[string]any)["name"] != "Ada" ||
		done["invoice"] != inv["id"] || done["metadata"].(map[string]any)["ghost_donation"] != "true" {
		t.Fatalf("completed: %v", done)
	}
	if inv["status"] != "paid" || inv["amount_paid"] != float64(500) || inv["billing_reason"] != "manual" || inv["subscription"] != nil ||
		inv["metadata"].(map[string]any)["ghost_donation"] != "true" || inv["customer"] != done["customer"] ||
		inv["payment_intent"] != done["payment_intent"] {
		t.Fatalf("invoice: %v", inv)
	}
	s = h.ok("POST", "/v1/checkout/sessions", "mode", "payment", "success_url", "http://x", "line_items[0][price]", price["id"].(string),
		"line_items[0][quantity]", "1", "custom_fields[0][key]", "note", "custom_fields[0][label][type]", "custom",
		"custom_fields[0][label][custom]", "Note", "custom_fields[0][type]", "text")
	if status, _ := h.visit(s["url"].(string)); status != 400 {
		t.Fatalf("a required custom field was left out: %d", status)
	}
	h.fails(400, "", "POST", "/v1/checkout/sessions", "mode", "subscription", "success_url", "http://x",
		"subscription_data[items][0][plan]", price["id"].(string), "invoice_creation[enabled]", "true")
	h.fails(400, "", "POST", "/v1/checkout/sessions", "mode", "payment", "success_url", "http://x", "line_items[0][price]", price["id"].(string),
		"line_items[0][quantity]", "1", "custom_fields[0][key]", "pick", "custom_fields[0][label][type]", "custom",
		"custom_fields[0][label][custom]", "Pick", "custom_fields[0][type]", "dropdown")
}

func TestGhostCheckoutGiftIdempotency(t *testing.T) {
	dir := t.TempDir()
	h := ghostHarness(t, dir)
	gift := []string{"mode", "payment", "managed_payments[enabled]", "false", "success_url", "http://ghost.test/?gift=1",
		"cancel_url", "http://ghost.test/", "automatic_tax[enabled]", "false", "metadata[ghost_gift]", "true",
		"metadata[gift_token]", "tok1", "customer_email", "ada@example.com", "submit_type", "pay", "invoice_creation[enabled]", "true",
		"line_items[0][price_data][currency]", "usd", "line_items[0][price_data][unit_amount]", "5000",
		"line_items[0][price_data][product_data][name]", "Gift subscription — Gold (1 year)", "line_items[0][quantity]", "1"}
	status, hdr, first := h.callKeyed("gift-tok1", "POST", "/v1/checkout/sessions", gift...)
	if status != 200 || first["amount_total"] != float64(5000) || hdr.Get("Idempotent-Replayed") != "" {
		t.Fatalf("first: %d %v", status, first)
	}
	status, hdr, again := h.callKeyed("gift-tok1", "POST", "/v1/checkout/sessions", gift...)
	if status != 200 || again["id"] != first["id"] || hdr.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("replay: %d %v", status, again)
	}
	status, _, e := h.callKeyed("gift-tok1", "POST", "/v1/checkout/sessions", append(gift, "metadata[x]", "1")...)
	if status != 400 || e["error"].(map[string]any)["type"] != "idempotency_error" {
		t.Fatalf("other parameters: %d %v", status, e)
	}
	status, _, e = h.callKeyed("gift-tok1", "POST", "/v1/customers", "email", "x@example.com")
	if status != 400 || e["error"].(map[string]any)["type"] != "idempotency_error" {
		t.Fatalf("other endpoint: %d %v", status, e)
	}
	if status, _, _ := h.callKeyed("k2", "POST", "/v1/checkout/sessions", "mode", "payment"); status != 400 {
		t.Fatalf("bad request: %d", status)
	}
	if status, _, s := h.callKeyed("k2", "POST", "/v1/checkout/sessions", gift...); status != 200 || s["id"] != "cs_doppel00000000000002" {
		t.Fatalf("after a failed check: %d %v", status, s)
	}
	h.visit(first["url"].(string))
	done := h.ok("GET", "/v1/checkout/sessions/"+first["id"].(string), "expand[0]", "line_items")
	if done["payment_status"] != "paid" || done["payment_intent"] == nil || done["invoice"] == nil ||
		done["line_items"].(map[string]any)["data"].([]any)[0].(map[string]any)["description"] != "Gift subscription — Gold (1 year)" {
		t.Fatalf("paid gift: %v", done)
	}
	h.close()
	next := ghostHarness(t, dir)
	if status, _, s := next.callKeyed("gift-tok1", "POST", "/v1/checkout/sessions", gift...); status != 200 || s["id"] == first["id"] {
		t.Fatalf("after reload: %d %v", status, s)
	}
}

func TestIdempotencyKeyReusedForAnotherRequest(t *testing.T) {
	h := ghostHarness(t, t.TempDir())
	key := "stripe-node-retry-0881f577-24e1-4a59-98fd-73e1036e4b6b"
	status, _, prod := h.callKeyed(key, "POST", "/v1/products", "name", "Seed process probe")
	if status != 200 {
		t.Fatalf("first: %d %v", status, prod)
	}
	for _, c := range []struct {
		path    string
		params  []string
		message string
	}{
		{"/v1/payment_intents", []string{"amount", "100", "currency", "usd"},
			"Keys for idempotent requests can only be used for the same endpoint they were first used for ('POST /v1/products' vs 'POST /v1/payment_intents'). Try using a key other than '" + key + "' if you meant to execute a different request."},
		{"/v1/products", []string{"name", "Another"},
			"Keys for idempotent requests can only be used with the same parameters they were first used with. Try using a key other than '" + key + "' if you meant to execute a different request."},
	} {
		status, hdr, e := h.callKeyed(key, "POST", c.path, c.params...)
		apiErr, _ := e["error"].(map[string]any)
		if status != 400 || apiErr["type"] != "idempotency_error" || apiErr["message"] != c.message || hdr.Get("Idempotent-Replayed") != "" {
			t.Fatalf("%s %v: %d %v", c.path, c.params, status, e)
		}
	}
	status, hdr, again := h.callKeyed(key, "POST", "/v1/products", "name", "Seed process probe")
	if status != 200 || again["id"] != prod["id"] || hdr.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("replay: %d %v", status, again)
	}
	if got := ids(h.ok("GET", "/v1/products")); got != "prod_doppel00000000000001" {
		t.Fatalf("the refused requests should create nothing: %s", got)
	}
	if got := ids(h.ok("GET", "/v1/payment_intents")); got != "" {
		t.Fatalf("the refused requests should create nothing: %s", got)
	}
}

func TestIdempotentFailureReplay(t *testing.T) {
	h := ghostHarness(t, t.TempDir())
	params := []string{"amount", "500", "currency", "usd", "confirm", "true", "allowed_payment_method_types[0]", "card", "payment_method", "pm_card_chargeDeclined"}
	status, _, first := h.callKeyed("decline", "POST", "/v1/payment_intents", params...)
	status2, hdr, second := h.callKeyed("decline", "POST", "/v1/payment_intents", params...)
	if status != 402 || status2 != status || !equalJSON(first, second) || hdr.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("error replay: %d %v / %d %v", status, first, status2, second)
	}
	if got := types(h.takeEvents()); got != "payment_intent.payment_failed" {
		t.Fatalf("replay emitted events: %s", got)
	}
}

func TestGhostCheckoutSetup(t *testing.T) {
	h := ghostHarness(t, t.TempDir())
	_, plus := h.seedPlans()
	s := h.ghostCheckout(plus["id"].(string), "customer_email", "ada@example.com")
	h.visit(s["url"].(string))
	s = h.ok("GET", "/v1/checkout/sessions/"+s["id"].(string))
	cusID, subID := s["customer"].(string), s["subscription"].(string)
	h.takeEvents()

	setup := h.ok("POST", "/v1/checkout/sessions", "mode", "setup", "managed_payments[enabled]", "false",
		"payment_method_types[0]", "card", "success_url", "http://ghost.test/?stripe=billing-update-success",
		"cancel_url", "http://ghost.test/?stripe=billing-update-cancel", "customer_email", "ada@example.com",
		"setup_intent_data[metadata][customer_id]", cusID)
	if setup["mode"] != "setup" || setup["payment_status"] != "no_payment_required" || setup["amount_total"] != nil ||
		setup["setup_intent"] != nil || setup["status"] != "open" {
		t.Fatalf("setup session: %v", setup)
	}
	if status, loc := h.visit(setup["url"].(string)); status != 303 || loc != "http://ghost.test/?stripe=billing-update-success" {
		t.Fatalf("pay: %d %s", status, loc)
	}
	events := h.takeEvents()
	if got := types(events); got != "setup_intent.succeeded checkout.session.completed" {
		t.Fatalf("events: %s", got)
	}
	done := dataObject(events[1])
	si := h.ok("GET", "/v1/setup_intents/"+done["setup_intent"].(string))
	if done["mode"] != "setup" || si["status"] != "succeeded" || si["metadata"].(map[string]any)["customer_id"] != cusID ||
		si["customer"] != nil || si["usage"] != "off_session" {
		t.Fatalf("setup intent: %v %v", done, si)
	}
	pmID := si["payment_method"].(string)
	pm := h.ok("POST", "/v1/payment_methods/"+pmID+"/attach", "customer", cusID)
	if pm["customer"] != cusID {
		t.Fatalf("attached: %v", pm)
	}
	h.ok("POST", "/v1/payment_methods/"+pmID+"/attach", "customer", cusID)
	other := h.ok("POST", "/v1/customers", "email", "bob@example.com")
	h.fails(400, "", "POST", "/v1/payment_methods/"+pmID+"/attach", "customer", other["id"].(string))
	h.fails(404, "resource_missing", "POST", "/v1/payment_methods/pm_nope/attach", "customer", cusID)
	h.fails(400, "resource_missing", "POST", "/v1/payment_methods/"+pmID+"/attach", "customer", "cus_nope")
	sub := h.ok("POST", "/v1/subscriptions/"+subID, "default_payment_method", pmID)
	if sub["default_payment_method"] != pmID {
		t.Fatalf("subscription: %v", sub)
	}
	events = h.takeEvents()
	if got := types(events); got != "payment_method.attached customer.subscription.updated" {
		t.Fatalf("events: %s", got)
	}
	if prev := events[1]["data"].(map[string]any)["previous_attributes"].(map[string]any); prev["default_payment_method"] == nil {
		t.Fatalf("previous attributes: %v", prev)
	}
	if card := h.ok("GET", "/v1/payment_methods/"+pmID)["card"].(map[string]any); card["last4"] != "4242" {
		t.Fatalf("card: %v", card)
	}
	h.fails(404, "resource_missing", "GET", "/v1/setup_intents/seti_nope")
	h.fails(400, "", "POST", "/v1/checkout/sessions", "mode", "setup", "payment_method_types[0]", "card", "success_url", "http://x",
		"line_items[0][price]", plus["id"].(string), "line_items[0][quantity]", "1")
	h.fails(400, "", "POST", "/v1/checkout/sessions", "mode", "subscription", "subscription_data[items][0][plan]", plus["id"].(string),
		"success_url", "http://x", "setup_intent_data[metadata][a]", "b")
}

func TestGhostCheckoutBranding(t *testing.T) {
	h := ghostHarness(t, t.TempDir())
	s := h.ok("POST", "/v1/checkout/sessions", "mode", "setup", "managed_payments[enabled]", "false",
		"payment_method_types[0]", "card", "success_url", "http://ghost.test/?stripe=billing-update-success",
		"metadata[ghost_checkout_preview]", "true")
	b := s["branding_settings"].(map[string]any)
	for k, want := range map[string]any{"display_name": accountDisplayName, "button_color": "#0074d4",
		"background_color": "#ffffff", "border_style": "rounded", "font_family": "default"} {
		if b[k] != want {
			t.Errorf("branding_settings[%s] = %v, want %v", k, b[k], want)
		}
	}
	expired := h.ok("POST", "/v1/checkout/sessions/"+s["id"].(string)+"/expire")
	if expired["status"] != "expired" || expired["branding_settings"] == nil {
		t.Fatalf("expired: %v", expired)
	}
	if got := strings.Join(h.eventTypes(), " "); got != "checkout.session.expired" {
		t.Fatalf("events: %s", got)
	}
}
