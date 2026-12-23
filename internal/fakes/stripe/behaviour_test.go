package stripe

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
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
			wantEvents = "charge.refunded charge.refund.updated payment_intent.canceled"
		}
		if events != wantEvents || charge["refunded"] != !on || (len(refunds) == 0) != on || (charge["amount_refunded"] == float64(1000)) == on {
			t.Fatalf("events %q, charge %v, refunds %v", events, charge, refunds)
		}
		if captured := charge["amount_captured"]; on && captured != 0.0 || !on && captured != nil {
			t.Fatalf("amount_captured: %v", captured)
		}
		if got := balanceOf(h); got != 0 {
			t.Fatalf("balance after a cancelled hold: %v", got)
		}
	})
}

func TestPartialCaptureRefundsUntilBasil(t *testing.T) {
	beforeAndOn(t, basil, func(t *testing.T, h *harness, on bool) {
		pi := h.heldPayment()
		h.ok("POST", "/v1/payment_intents/"+pi["id"].(string)+"/capture", "amount_to_capture", "600")
		wantEvents, released := "charge.captured payment_intent.succeeded", 0.0
		if !on {
			wantEvents, released = "charge.captured charge.refunded charge.refund.updated payment_intent.succeeded", 400
		}
		charge := h.ok("GET", "/v1/charges/"+pi["latest_charge"].(string))
		if events := types(h.takeEvents()); events != wantEvents || charge["amount_captured"] != 600.0 || charge["amount_refunded"] != released || charge["refunded"] != false {
			t.Fatalf("events %q, charge %v", events, charge)
		}
		if got := balanceOf(h); got != 600 {
			t.Fatalf("balance after capturing 600: %v", got)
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
		a = h.ok("POST", "/v1/accounts", "type", "express", "business_profile[url]", "https://shop.example", "business_profile[name]", "Ada")
		if got := field(a, "settings", "payments", "statement_descriptor"); on && got != "ADA" {
			t.Fatalf("the name comes before the URL: %v", got)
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
	type fixture struct{ price, customer, sub, coupon, intent string }
	session := func(params ...string) []string {
		return append([]string{"POST", "/v1/checkout/sessions", "success_url", "http://x"}, params...)
	}
	for _, c := range []struct {
		name, date, param, code string
		call                    func(x fixture) []string
	}{
		{"subscription_data[items]", v2022Aug, "subscription_data[items]", "parameter_unknown", func(x fixture) []string {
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
		{"ui_mode", dahlia, "ui_mode", "parameter_invalid_string", func(x fixture) []string {
			return session("mode", "subscription", "line_items[0][price]", x.price, "line_items[0][quantity]", "1", "ui_mode", "hosted")
		}},
		{"payment_method_types on a payment", endive, "payment_method_types", "payment_method_types_no_longer_supported", func(fixture) []string {
			return []string{"POST", "/v1/payment_intents", "amount", "5", "currency", "usd", "payment_method_types[0]", "card"}
		}},
		{"payment_method_types on an update", endive, "payment_method_types", "payment_method_types_no_longer_supported", func(x fixture) []string {
			return []string{"POST", "/v1/payment_intents/" + x.intent, "payment_method_types[0]", "card"}
		}},
		{"payment_method_types on a confirmation", endive, "payment_method_types", "payment_method_types_no_longer_supported", func(x fixture) []string {
			return []string{"POST", "/v1/payment_intents/" + x.intent + "/confirm", "payment_method_types[0]", "card"}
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
				x.intent = h.ok("POST", "/v1/payment_intents", "amount", "5", "currency", "usd", "payment_method", "pm_card_visa")["id"].(string)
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

func balanceOf(h *harness) int64 {
	h.t.Helper()
	var total int64
	for _, k := range []string{"available", "pending"} {
		for _, b := range h.ok("GET", "/v1/balance")[k].([]any) {
			total += jsonInt(b.(map[string]any)["amount"])
		}
	}
	return total
}

func TestCouponOnACustomerIsRefused(t *testing.T) {
	beforeAndOn(t, basil, func(t *testing.T, h *harness, on bool) {
		customer := h.buyer()
		for _, param := range []string{"coupon", "promotion_code"} {
			for _, path := range []string{"/v1/customers", "/v1/customers/" + customer} {
				e := h.fails(400, "", "POST", path, param, "HALF")
				if e["param"] != param || (e["code"] == "parameter_unknown") != on || strings.Contains(e["message"].(string), "does not support") == on {
					t.Errorf("%s on %s: %v", param, path, e)
				}
			}
		}
	})
}

func TestCouponInAnotherCurrencyIsRefused(t *testing.T) {
	h := newHarness(t, t.TempDir())
	coupon := h.ok("POST", "/v1/coupons", "amount_off", "100", "currency", "eur", "duration", "once")["id"].(string)
	if e := h.fails(400, "", "POST", "/v1/subscriptions", "customer", h.buyer(), "items[0][price]", h.plan(), "discounts[0][coupon]", coupon); !strings.Contains(e["message"].(string), "currency") {
		t.Fatalf("%v", e)
	}
}

func TestCancellingAPaymentWithoutAHoldMakesNoRefund(t *testing.T) {
	beforeAndOn(t, basil, func(t *testing.T, h *harness, _ bool) {
		h.version = "2025-02-24.acacia"
		pi := h.ok("POST", "/v1/payment_intents", "amount", "500", "currency", "usd", "payment_method", "pm_card_visa_chargeDeclined")["id"].(string)
		h.fails(402, "card_declined", "POST", "/v1/payment_intents/"+pi+"/confirm", "return_url", "http://x")
		h.takeEvents()
		h.ok("POST", "/v1/payment_intents/"+pi+"/cancel")
		h.wantEvents("cancel", "payment_intent.canceled")
		if refunds := h.ok("GET", "/v1/refunds")["data"].([]any); len(refunds) != 0 {
			t.Fatalf("refunds: %v", refunds)
		}
	})
}

func TestOldUIModesAreRefusedAsInvalidFromDahlia(t *testing.T) {
	beforeAndOn(t, dahlia, func(t *testing.T, h *harness, on bool) {
		for _, ui := range []string{"embedded", "custom"} {
			e := h.fails(400, "", "POST", "/v1/checkout/sessions", "mode", "subscription", "success_url", "http://x", "line_items[0][price]", h.plan(), "line_items[0][quantity]", "1", "ui_mode", ui)
			if strings.HasPrefix(e["message"].(string), "Invalid ui_mode") != on || strings.Contains(e["message"].(string), "does not support") == on {
				t.Errorf("%s: %v", ui, e)
			}
		}
	})
}

func TestFlexibleBillingMode(t *testing.T) {
	h := newHarness(t, t.TempDir())
	price, customer := h.plan(), h.buyer()
	create := map[string][]string{
		"billing_mode": {"/v1/subscriptions", "customer", customer, "items[0][price]", price},
		"subscription_data[billing_mode]": {"/v1/checkout/sessions", "mode", "subscription", "success_url", "http://x",
			"line_items[0][price]", price, "line_items[0][quantity]", "1"},
	}
	for prefix, call := range create {
		ask := func(params ...string) []string {
			out := append([]string{}, call[1:]...)
			for i := 0; i < len(params); i += 2 {
				out = append(out, prefix+params[i], params[i+1])
			}
			return out
		}
		h.ok("POST", call[0], ask("[type]", "flexible", "[flexible][proration_discounts]", "included")...)
		if e := h.fails(400, "", "POST", call[0], ask("[type]", "flexible", "[flexible][proration_discounts]", "itemized")...); !strings.Contains(e["message"].(string), "does not support") {
			t.Errorf("%s: %v", prefix, e)
		}
		h.fails(400, "parameter_unknown", "POST", call[0], ask("[type]", "flexible", "[flexible][nonsense]", "1")...)
		h.fails(400, "", "POST", call[0], ask("[type]", "classic", "[flexible][proration_discounts]", "included")...)
	}
	sub := h.ok("POST", "/v1/subscriptions", create["billing_mode"][1:]...)
	if got := field(sub, "billing_mode", "flexible", "proration_discounts"); got != "included" {
		t.Errorf("proration_discounts: %v", got)
	}
}

func TestFlexibleBillingIsNamedWhenItMatters(t *testing.T) {
	for _, mode := range []string{"classic", "flexible"} {
		h := newHarness(t, t.TempDir())
		sub := h.ok("POST", "/v1/subscriptions", "customer", h.buyer(), "items[0][price]", h.plan(), "billing_mode[type]", mode)
		item := field(sub, "items", "data").([]any)[0].(map[string]any)["id"].(string)
		warned := func(params ...string) bool {
			h.ok("POST", "/v1/subscriptions/"+sub["id"].(string), params...)
			calls := h.recorded(record.Request)
			return strings.Contains(strings.Join(calls[len(calls)-1].APIVersionWarnings, " "), "billing_mode is flexible")
		}
		if warned("metadata[a]", "1") {
			t.Errorf("%s: warned about a change that bills nothing", mode)
		}
		if got := warned("items[0][id]", item, "items[0][quantity]", "3", "proration_behavior", "always_invoice"); got != (mode == "flexible") {
			t.Errorf("%s: warned %v", mode, got)
		}
		sub = h.ok("POST", "/v1/subscriptions", "customer", h.buyer(), "items[0][price]", h.plan(), "billing_mode[type]", mode, "trial_period_days", "7")
		if warned("trial_end", strconv.FormatInt(h.f.now()+20*86400, 10)) {
			t.Errorf("%s: warned about a longer trial", mode)
		}
		if got := warned("trial_end", "now"); got != (mode == "flexible") {
			t.Errorf("%s, trial_end=now: warned %v", mode, got)
		}
	}
}

func TestMethodsChosenLaterNeedNoReturnURL(t *testing.T) {
	for _, version := range []string{"2024-06-20", "2026-08-26.dahlia", latestVersion().shape} {
		for _, param := range []string{"payment_method_types[0]", "allowed_payment_method_types[0]"} {
			if version >= endive && param == "payment_method_types[0]" {
				continue
			}
			h := newHarness(t, t.TempDir())
			h.version = version
			create := func() string {
				return "/v1/payment_intents/" + h.ok("POST", "/v1/payment_intents", "amount", "500", "currency", "usd", "payment_method", "pm_card_visa")["id"].(string)
			}
			onConfirm, onUpdate := create(), create()
			h.fails(400, "", "POST", onConfirm+"/confirm")
			h.fails(400, "resource_missing", "POST", onConfirm+"/confirm", param, "card", "payment_method", "pm_nope")
			if e := h.fails(400, "", "POST", onConfirm+"/confirm"); e["param"] != "return_url" {
				t.Errorf("%s: a refused confirmation changed the payment: %v", version, e)
			}
			h.ok("POST", onConfirm+"/confirm", param, "card", "error_on_requires_action", "true")
			h.ok("POST", onUpdate, param, "card")
			h.ok("POST", onUpdate+"/confirm", "error_on_requires_action", "true")
		}
	}
}

func TestRefusedConfirmationChangesNothing(t *testing.T) {
	h := newHarness(t, t.TempDir())
	h.version = "2024-06-20"
	pi := h.ok("POST", "/v1/payment_intents", "amount", "500", "currency", "usd", "payment_method", "pm_card_visa")
	id := pi["id"].(string)
	stored := copyValue(h.f.data.Objects[id])
	refused := func(param string, params ...string) {
		t.Helper()
		if e := h.fails(400, "", "POST", "/v1/payment_intents/"+id+"/confirm", params...); param != "" && e["param"] != param {
			t.Errorf("%v: %v", params, e)
		}
		if now := h.f.data.Objects[id]; !reflect.DeepEqual(stored, copyValue(now)) {
			t.Errorf("%v changed the payment:\n%v\n%v", params, stored, now)
		}
	}
	refused("", "allowed_payment_method_types[0]", "card", "payment_method_options[card][capture_method]", "bogus")
	refused("return_url")
	refused("", "allowed_payment_method_types[0]", "card", "error_on_requires_action", "maybe")
	refused("return_url")
	calls := h.recorded(record.Request)
	for _, c := range calls {
		if strings.Contains(strings.Join(c.APIVersionWarnings, " "), "without a return_url") {
			t.Errorf("a refused confirmation warned: %v", c.APIVersionWarnings)
		}
	}
}

func TestConfirmingWithoutReturnURLAfterChoosingMethodsWarns(t *testing.T) {
	const choice = "allowed_payment_method_types[0]"
	for name, c := range map[string]struct {
		create, update, confirm []string
		want                    bool
	}{
		"chosen on the confirmation": {confirm: []string{choice, "card"}, want: true},
		"chosen on an update":        {update: []string{choice, "card"}, want: true},
		"chosen at the start":        {create: []string{choice, "card"}},
		"no redirects":               {create: []string{"automatic_payment_methods[enabled]", "true", "automatic_payment_methods[allow_redirects]", "never"}, confirm: []string{choice, "card"}},
		"with a return_url":          {confirm: []string{choice, "card", "return_url", "http://x"}},
		"off session":                {update: []string{choice, "card"}, confirm: []string{"off_session", "true"}},
		"declined":                   {confirm: []string{choice, "card", "payment_method", "pm_card_chargeDeclined"}, want: true},
	} {
		h := newHarness(t, t.TempDir())
		h.version = "2024-06-20"
		pi := h.ok("POST", "/v1/payment_intents", append([]string{"amount", "500", "currency", "usd", "payment_method", "pm_card_visa"}, c.create...)...)
		path := "/v1/payment_intents/" + pi["id"].(string)
		if c.update != nil {
			h.ok("POST", path, c.update...)
		}
		want := 200
		if name == "declined" {
			want = 402
		}
		if status, out := h.call("POST", path+"/confirm", c.confirm...); status != want {
			t.Errorf("%s: %d %v", name, status, out)
		}
		calls := h.recorded(record.Request)
		if got := strings.Contains(strings.Join(calls[len(calls)-1].APIVersionWarnings, " "), "without a return_url"); got != c.want {
			t.Errorf("%s: warned %v", name, got)
		}
	}
}

func TestErrorOnActionIsTheSameInOneCallAndTwo(t *testing.T) {
	beforeAndOn(t, v2023Aug, func(t *testing.T, h *harness, on bool) {
		create := []string{"amount", "500", "currency", "usd", "payment_method", "pm_card_visa", "automatic_payment_methods[enabled]", "true"}
		confirm := []string{"error_on_requires_action", "true", "return_url", "http://x"}
		one, _ := h.call("POST", "/v1/payment_intents", append(append([]string{"confirm", "true"}, create...), confirm...)...)
		pi := h.ok("POST", "/v1/payment_intents", create...)
		two, _ := h.call("POST", "/v1/payment_intents/"+pi["id"].(string)+"/confirm", confirm...)
		if one != two || (one == 400) != on {
			t.Fatalf("one call %d, two calls %d", one, two)
		}
	})
}

func TestCheckoutCreatesItsPaymentEarlyUntilAugust2022(t *testing.T) {
	beforeAndOn(t, v2022Aug, func(t *testing.T, h *harness, on bool) {
		session := func(amount string) map[string]any {
			return h.ok("POST", "/v1/checkout/sessions", "mode", "payment", "success_url", "http://x", "line_items[0][price_data][currency]", "usd",
				"line_items[0][price_data][unit_amount]", amount, "line_items[0][price_data][product_data][name]", "Mug", "line_items[0][quantity]", "1",
				"payment_intent_data[metadata][order]", "7")
		}
		paid, expired := session("500"), session("500")
		if (paid["payment_intent"] == nil) != on {
			t.Fatalf("payment_intent: %v", paid["payment_intent"])
		}
		early := paid["payment_intent"]
		if !on {
			path := "/v1/payment_intents/" + early.(string)
			if pi := h.ok("GET", path); pi["status"] != "requires_payment_method" || pi["amount"] != 500.0 || field(pi, "metadata", "order") != "7" {
				t.Fatalf("before the customer pays: %v", pi)
			}
			h.ok("POST", path, "metadata[seen]", "yes")
			h.fails(400, "", "POST", path+"/cancel")
			h.fails(400, "", "POST", path+"/confirm", "payment_method", "pm_card_visa")
		}
		h.takeEvents()
		h.visit(paid["url"].(string))
		h.wantEvents("paying", "payment_intent.succeeded checkout.session.completed")
		done := h.ok("GET", "/v1/checkout/sessions/"+paid["id"].(string), "expand[0]", "payment_intent")
		pi := done["payment_intent"].(map[string]any)
		if pi["status"] != "succeeded" || pi["customer"] != done["customer"] || !on && (pi["id"] != early || field(pi, "metadata", "seen") != "yes" || field(pi, "metadata", "order") != "7") {
			t.Fatalf("once paid: %v", pi)
		}
		h.ok("POST", "/v1/checkout/sessions/"+expired["id"].(string)+"/expire")
		want := "checkout.session.expired"
		if !on {
			want = "payment_intent.canceled " + want
			if pi := h.ok("GET", "/v1/payment_intents/"+expired["payment_intent"].(string)); pi["status"] != "canceled" {
				t.Fatalf("once expired: %v", pi)
			}
		}
		h.wantEvents("expiring", want)
		if s := h.ok("POST", "/v1/checkout/sessions", "mode", "setup", "currency", "usd", "success_url", "http://x"); s["payment_intent"] != nil {
			t.Fatalf("a setup session has a payment: %v", s)
		}
	})
}

func TestRequestsAreRecordedAsSent(t *testing.T) {
	h := newHarness(t, t.TempDir())
	last := func() map[string]any {
		calls := h.recorded(record.Request)
		return calls[len(calls)-1].Request.(map[string]any)
	}
	h.version = "2025-12-15.clover"
	h.ok("POST", "/v1/checkout/sessions", "mode", "subscription", "success_url", "http://x", "line_items[0][price]", h.plan(), "line_items[0][quantity]", "1", "ui_mode", "hosted_page")
	if got := last()["ui_mode"]; got != "hosted_page" {
		t.Errorf("ui_mode: %v", got)
	}
	h.ok("POST", "/v1/payment_intents", "amount", "500", "currency", "usd", "return_url", "http://x")
	if got := last(); len(got) != 3 {
		t.Errorf("payment: %v", got)
	}
	h.version = "2023-10-16"
	h.ok("POST", "/v1/products", "name", "Plus", "features[0][name]", "Support")
	if got := last(); got["features"] == nil || got["marketing_features"] != nil {
		t.Errorf("product: %v", got)
	}
}
