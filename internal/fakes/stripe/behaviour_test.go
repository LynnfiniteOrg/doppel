package stripe

import (
	"strings"
	"testing"
)

func previousVersion(t *testing.T, version string) string {
	t.Helper()
	for i, v := range supportedVersions {
		if v == version && i > 0 {
			return supportedVersions[i-1]
		}
	}
	t.Fatalf("no version before %s", version)
	return ""
}

func beforeAndOn(t *testing.T, date string, test func(t *testing.T, h *harness, on bool)) {
	t.Helper()
	for _, version := range []string{previousVersion(t, date), date} {
		t.Run(version, func(t *testing.T) {
			h := newHarness(t, t.TempDir())
			h.version = version
			test(t, h, version == date)
		})
	}
}

func (h *harness) heldPayment() map[string]any {
	h.t.Helper()
	pi := h.paid("pm_card_visa", "capture_method", "manual", "return_url", "http://x")
	h.takeEvents()
	return pi
}

func (h *harness) plan() string {
	h.t.Helper()
	return h.ok("POST", "/v1/prices", "currency", "usd", "unit_amount", "1200", "recurring[interval]", "month", "product_data[name]", "Plus")["id"].(string)
}

func (h *harness) buyer() string {
	h.t.Helper()
	customer := h.ok("POST", "/v1/customers", "email", "a@example.com")["id"].(string)
	card := h.ok("POST", "/v1/payment_methods/pm_card_visa/attach", "customer", customer)["id"].(string)
	h.ok("POST", "/v1/customers/"+customer, "invoice_settings[default_payment_method]", card)
	return customer
}

func TestCancelledHoldRefundsUntilBasil(t *testing.T) {
	beforeAndOn(t, basil, func(t *testing.T, h *harness, on bool) {
		pi := h.heldPayment()
		h.ok("POST", "/v1/payment_intents/"+pi["id"].(string)+"/cancel")
		charge := h.ok("GET", "/v1/charges/"+pi["latest_charge"].(string))
		refunds := h.ok("GET", "/v1/refunds", "payment_intent", pi["id"].(string))["data"].([]any)
		events, wantEvents := types(h.takeEvents()), "payment_intent.canceled"
		if !on {
			wantEvents = "charge.refunded payment_intent.canceled"
		}
		if events != wantEvents || charge["refunded"] != !on || (len(refunds) == 0) != on || (charge["amount_refunded"] == float64(1000)) == on {
			t.Fatalf("events %q, charge %v, refunds %v", events, charge, refunds)
		}
	})
}

func TestPartialCaptureRefundsUntilBasil(t *testing.T) {
	beforeAndOn(t, basil, func(t *testing.T, h *harness, on bool) {
		pi := h.heldPayment()
		h.ok("POST", "/v1/payment_intents/"+pi["id"].(string)+"/capture", "amount_to_capture", "600")
		wantEvents, released := "charge.captured payment_intent.succeeded", 0.0
		if !on {
			wantEvents, released = "charge.captured charge.refunded payment_intent.succeeded", 400
		}
		charge := h.ok("GET", "/v1/charges/"+pi["latest_charge"].(string))
		if events := types(h.takeEvents()); events != wantEvents || charge["amount_captured"] != 600.0 || charge["amount_refunded"] != released || charge["refunded"] != false {
			t.Fatalf("events %q, charge %v", events, charge)
		}
		h.fails(400, "amount_too_large", "POST", "/v1/refunds", "charge", charge["id"].(string), "amount", "601")
		h.ok("POST", "/v1/refunds", "charge", charge["id"].(string), "amount", "200")
		h.ok("POST", "/v1/refunds", "charge", charge["id"].(string))
		charge = h.ok("GET", "/v1/charges/"+charge["id"].(string))
		if charge["amount_refunded"] != released+600 || charge["refunded"] != true {
			t.Fatalf("after refunding all of it: %v", charge)
		}
	})
}

func TestFullCaptureNeverRefunds(t *testing.T) {
	beforeAndOn(t, basil, func(t *testing.T, h *harness, _ bool) {
		pi := h.heldPayment()
		h.ok("POST", "/v1/payment_intents/"+pi["id"].(string)+"/capture")
		h.wantEvents("capture", "charge.captured payment_intent.succeeded")
	})
}

func TestCheckoutSubscriptionComesAfterPaymentFromBasil(t *testing.T) {
	beforeAndOn(t, basil, func(t *testing.T, h *harness, on bool) {
		s := h.ok("POST", "/v1/checkout/sessions", "mode", "subscription", "success_url", "http://x", "line_items[0][price]", h.plan(), "line_items[0][quantity]", "1")
		h.takeEvents()
		if status, body := h.visit(s["url"].(string)); status != 303 {
			t.Fatalf("checkout: %d %s", status, body)
		}
		want := "customer.subscription.created payment_intent.succeeded"
		if on {
			want = "payment_intent.succeeded customer.subscription.created"
		}
		if got := types(h.takeEvents()); got != want+" invoice.paid invoice.payment_succeeded checkout.session.completed" {
			t.Fatalf("events %q", got)
		}
	})
}

func TestSubscriptionsAreFlexibleFromClover(t *testing.T) {
	mode := func(h *harness, sub string) any {
		h.t.Helper()
		_, newest := h.callAs(latestVersion().shape, "GET", "/v1/subscriptions/"+sub)
		return field(newest, "billing_mode", "type")
	}
	beforeAndOn(t, clover, func(t *testing.T, h *harness, on bool) {
		price, customer, want := h.plan(), h.buyer(), "classic"
		if on {
			want = "flexible"
		}
		create := func(params ...string) string {
			t.Helper()
			return h.ok("POST", "/v1/subscriptions", append([]string{"customer", customer, "items[0][price]", price}, params...)...)["id"].(string)
		}
		if got := mode(h, create()); got != want {
			t.Errorf("by default: %v", got)
		}
		for _, chosen := range []string{"classic", "flexible"} {
			if got := mode(h, create("billing_mode[type]", chosen)); got != chosen {
				t.Errorf("asked for %s: %v", chosen, got)
			}
		}
		s := h.ok("POST", "/v1/checkout/sessions", "mode", "subscription", "success_url", "http://x", "line_items[0][price]", price, "line_items[0][quantity]", "1")
		h.visit(s["url"].(string))
		if got := mode(h, h.ok("GET", "/v1/checkout/sessions/"+s["id"].(string))["subscription"].(string)); got != want {
			t.Errorf("from Checkout: %v", got)
		}
	})
}

func TestReturnURLIsNeededFromAugust2023(t *testing.T) {
	beforeAndOn(t, v2023Aug, func(t *testing.T, h *harness, on bool) {
		create := []string{"amount", "1000", "currency", "usd", "payment_method", "pm_card_visa"}
		pay := func(params ...string) (int, map[string]any) {
			return h.call("POST", "/v1/payment_intents", append(append(create, "confirm", "true"), params...)...)
		}
		status, out := pay()
		if (status == 400) != on || on && field(out, "error", "param") != "return_url" {
			t.Errorf("no return_url: %d %v", status, out)
		}
		for _, params := range [][]string{{"return_url", "http://x"}, {"off_session", "true"}, {"payment_method_types[0]", "card"},
			{"automatic_payment_methods[enabled]", "true", "automatic_payment_methods[allow_redirects]", "never"}, {"allowed_payment_method_types[0]", "card"}} {
			if status, out := pay(params...); status != 200 {
				t.Errorf("%v: %d %v", params, status, out)
			}
		}
		later := h.ok("POST", "/v1/payment_intents", create...)["id"].(string)
		if status, out := h.call("POST", "/v1/payment_intents/"+later+"/confirm"); (status == 400) != on {
			t.Errorf("confirming later: %d %v", status, out)
		}
		if on {
			h.ok("POST", "/v1/payment_intents/"+later+"/confirm", "return_url", "http://x")
		}
	})
}

func TestErrorOnActionNeedsAChoiceOfMethods(t *testing.T) {
	beforeAndOn(t, v2023Aug, func(t *testing.T, h *harness, on bool) {
		if status, out := h.pay("pm_card_visa", "error_on_requires_action", "true", "return_url", "http://x", "allowed_payment_method_types[0]", ""); status != 400 {
			t.Fatalf("an empty choice: %d %v", status, out)
		}
		status, out := h.call("POST", "/v1/payment_intents", "amount", "5", "currency", "usd", "confirm", "true", "payment_method", "pm_card_visa",
			"return_url", "http://x", "error_on_requires_action", "true")
		if (status == 400) != on {
			t.Fatalf("%d %v", status, out)
		}
	})
}

func TestCaptureMethodDefault(t *testing.T) {
	beforeAndOn(t, v2024Apr, func(t *testing.T, h *harness, on bool) {
		want := "automatic"
		if on {
			want = "automatic_async"
		}
		if pi := h.ok("POST", "/v1/payment_intents", "amount", "5", "currency", "usd"); pi["capture_method"] != want {
			t.Fatalf("%v", pi["capture_method"])
		}
	})
}

func TestCheckoutDefaults(t *testing.T) {
	session := func(h *harness) map[string]any {
		h.t.Helper()
		return h.ok("POST", "/v1/checkout/sessions", "mode", "payment", "success_url", "http://x", "line_items[0][price_data][currency]", "usd",
			"line_items[0][price_data][unit_amount]", "500", "line_items[0][price_data][product_data][name]", "Mug", "line_items[0][quantity]", "1")
	}
	beforeAndOn(t, v2022Aug, func(t *testing.T, h *harness, on bool) {
		s := session(h)
		h.visit(s["url"].(string))
		if s = h.ok("GET", "/v1/checkout/sessions/"+s["id"].(string)); (s["customer"] == nil) != on {
			t.Fatalf("customer: %v", s["customer"])
		}
	})
	beforeAndOn(t, v2023Aug, func(t *testing.T, h *harness, on bool) {
		if s := session(h); (s["payment_method_collection"] == "if_required") != on {
			t.Fatalf("payment_method_collection: %v", s["payment_method_collection"])
		}
	})
}

func TestStatementDescriptorDefault(t *testing.T) {
	beforeAndOn(t, "2023-10-16", func(t *testing.T, h *harness, on bool) {
		a := h.ok("POST", "/v1/accounts", "type", "express", "business_profile[name]", "Ada's Bakery")
		if got := field(a, "settings", "payments", "statement_descriptor"); on && got != "ADAS BAKERY" || !on && got != nil {
			t.Fatalf("%v", got)
		}
		a = h.ok("POST", "/v1/accounts", "type", "express", "business_profile[name]", "Ada", "settings[payments][statement_descriptor]", "SHOP")
		if got := field(a, "settings", "payments", "statement_descriptor"); got != "SHOP" {
			t.Fatalf("a chosen one: %v", got)
		}
	})
}

func TestTotalCountExpansionEndsWithBasil(t *testing.T) {
	beforeAndOn(t, basil, func(t *testing.T, h *harness, on bool) {
		for range 3 {
			h.ok("POST", "/v1/customers")
		}
		status, out := h.call("GET", "/v1/customers", "limit", "1", "expand[0]", "total_count")
		if on && (status != 400 || field(out, "error", "code") != "property_forbidden") || !on && out["total_count"] != 3.0 {
			t.Fatalf("%d %v", status, out)
		}
	})
}

func TestForeverAmountCouponsWorkInEveryVersion(t *testing.T) {
	h := newHarness(t, t.TempDir())
	for _, version := range supportedVersions {
		h.version = version
		h.ok("POST", "/v1/coupons", "amount_off", "100", "currency", "usd", "duration", "forever")
	}
}

func TestParametersChangeOnTheirDate(t *testing.T) {
	type fixture struct{ price, customer, sub, coupon string }
	session := func(params ...string) []string {
		return append([]string{"POST", "/v1/checkout/sessions", "success_url", "http://x"}, params...)
	}
	for _, c := range []struct {
		name, date, param, code string
		call                    func(x fixture) []string
	}{
		{"subscription_data[items]", v2022Nov, "subscription_data[items]", "parameter_unknown", func(x fixture) []string {
			return session("customer", x.customer, "subscription_data[items][0][plan]", x.price)
		}},
		{"product features", v2024Apr, "features", "parameter_unknown", func(fixture) []string {
			return []string{"POST", "/v1/products", "name", "Plus", "features[0][name]", "Support"}
		}},
		{"coupon on a new subscription", basil, "coupon", "parameter_unknown", func(x fixture) []string {
			return []string{"POST", "/v1/subscriptions", "customer", x.customer, "items[0][price]", x.price, "coupon", x.coupon}
		}},
		{"coupon on a subscription", basil, "coupon", "parameter_unknown", func(x fixture) []string {
			return []string{"POST", "/v1/subscriptions/" + x.sub, "coupon", x.coupon}
		}},
		{"coupon on a customer", basil, "coupon", "parameter_unknown", func(x fixture) []string { return []string{"POST", "/v1/customers", "coupon", x.coupon} }},
		{"ui_mode", dahlia, "ui_mode", "parameter_invalid_string", func(x fixture) []string {
			return session("mode", "subscription", "line_items[0][price]", x.price, "line_items[0][quantity]", "1", "ui_mode", "hosted")
		}},
		{"payment_method_types on a payment", endive, "payment_method_types", "payment_method_types_no_longer_supported", func(fixture) []string {
			return []string{"POST", "/v1/payment_intents", "amount", "5", "currency", "usd", "payment_method_types[0]", "card"}
		}},
		{"payment_method_types in Checkout", endive, "payment_method_types", "payment_method_types_no_longer_supported", func(x fixture) []string {
			return session("mode", "subscription", "line_items[0][price]", x.price, "line_items[0][quantity]", "1", "payment_method_types[0]", "card")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			beforeAndOn(t, c.date, func(t *testing.T, h *harness, on bool) {
				x := fixture{price: h.plan(), customer: h.buyer()}
				x.sub = h.ok("POST", "/v1/subscriptions", "customer", x.customer, "items[0][price]", x.price)["id"].(string)
				x.coupon = h.ok("POST", "/v1/coupons", "percent_off", "10", "duration", "once")["id"].(string)
				call := c.call(x)
				if on {
					if e := h.fails(400, c.code, call[0], call[1], call[2:]...); e["param"] != c.param {
						t.Fatalf("%v", e)
					}
					return
				}
				h.ok(call[0], call[1], call[2:]...)
			})
		})
	}
}

func TestDiscountsReplaceCoupon(t *testing.T) {
	for _, version := range []string{"2025-02-24.acacia", latestVersion().shape} {
		h := newHarness(t, t.TempDir())
		h.version = version
		price, customer := h.plan(), h.buyer()
		coupon := h.ok("POST", "/v1/coupons", "percent_off", "50", "duration", "forever")["id"].(string)
		sub := h.ok("POST", "/v1/subscriptions", "customer", customer, "items[0][price]", price, "discounts[0][coupon]", coupon, "expand[0]", "latest_invoice")
		if len(sub["discounts"].([]any)) != 1 || field(sub, "latest_invoice", "amount_due") != 600.0 {
			t.Fatalf("%s: %v", version, sub)
		}
		if sub = h.ok("POST", "/v1/subscriptions/"+sub["id"].(string), "discounts", ""); len(sub["discounts"].([]any)) != 0 {
			t.Fatalf("%s: removing it: %v", version, sub["discounts"])
		}
		e := h.fails(400, "resource_missing", "POST", "/v1/subscriptions/"+sub["id"].(string), "discounts[0][coupon]", "nope")
		if e["param"] != "discounts[0][coupon]" {
			t.Fatalf("%s: %v", version, e)
		}
	}
}

func TestOldPaymentsNeedNoReturnURL(t *testing.T) {
	h := newHarness(t, t.TempDir())
	pi := h.ok("POST", "/v1/payment_intents", "amount", "5", "currency", "usd", "payment_method", "pm_card_visa")
	stored := h.f.data.Objects[pi["id"].(string)]
	for k := range stored {
		if strings.HasPrefix(k, hidden) {
			delete(stored, k)
		}
	}
	h.ok("POST", "/v1/payment_intents/"+pi["id"].(string)+"/confirm")
}
