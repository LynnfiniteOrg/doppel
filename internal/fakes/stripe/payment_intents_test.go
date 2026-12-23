package stripe

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func (h *harness) pay(card string, params ...string) (int, map[string]any) {
	h.t.Helper()
	return h.call("POST", "/v1/payment_intents", append([]string{"amount", "1000", "currency", "usd", "confirm", "true", "allowed_payment_method_types[0]", "card",
		"payment_method", card}, params...)...)
}

func (h *harness) paid(card string, params ...string) map[string]any {
	h.t.Helper()
	status, pi := h.pay(card, params...)
	if status != 200 {
		h.t.Fatalf("%s: %d %v", card, status, pi)
	}
	return pi
}

func (h *harness) wantEvents(what, want string) {
	h.t.Helper()
	if got := types(h.takeEvents()); got != want {
		h.t.Fatalf("%s: events %q, want %q", what, got, want)
	}
}

func field(obj map[string]any, path ...string) any {
	var v any = obj
	for _, k := range path {
		m, _ := v.(map[string]any)
		v = m[k]
	}
	return v
}

func TestDecliningCards(t *testing.T) {
	h := newHarness(t, t.TempDir())
	customer := h.ok("POST", "/v1/customers")["id"].(string)
	for _, c := range []struct{ card, code, decline string }{
		{"pm_card_visa_chargeDeclined", "card_declined", "generic_decline"},
		{"pm_card_visa_chargeDeclinedInsufficientFunds", "card_declined", "insufficient_funds"},
		{"pm_card_visa_chargeDeclinedLostCard", "card_declined", "lost_card"},
		{"pm_card_visa_chargeDeclinedStolenCard", "card_declined", "stolen_card"},
		{"pm_card_visa_chargeDeclinedVelocityLimitExceeded", "card_declined", "card_velocity_exceeded"},
		{"pm_card_chargeDeclinedExpiredCard", "expired_card", ""},
		{"pm_card_chargeDeclinedIncorrectCvc", "incorrect_cvc", ""},
		{"pm_card_chargeDeclinedProcessingError", "processing_error", ""},
		{"pm_card_chargeDeclinedFraudulent", "card_declined", "fraudulent"},
		{"pm_card_chargeDeclinedInsufficientFunds", "card_declined", "insufficient_funds"},
		{"pm_card_threeDSecureRequiredProcessingError", "card_declined", "generic_decline"},
		{"pm_card_chargeCustomerFail", "card_declined", "generic_decline"},
	} {
		status, out := h.pay(c.card)
		e, _ := out["error"].(map[string]any)
		decline, _ := e["decline_code"].(string)
		if status != 402 || e["type"] != "card_error" || e["code"] != c.code || decline != c.decline ||
			field(e, "payment_intent", "status") != "requires_payment_method" {
			t.Errorf("%s: %d %v", c.card, status, out)
			continue
		}
		id, _ := e["charge"].(string)
		charge := h.ok("GET", "/v1/charges/"+id)
		if charge["status"] != "failed" || charge["paid"] != false || charge["failure_code"] != c.code {
			t.Errorf("%s left the charge %v", c.card, charge)
		}
		h.fails(400, "charge_not_refundable", "POST", "/v1/refunds", "charge", id)
		h.wantEvents(c.card, "payment_intent.payment_failed")
		if attachable := testCards[c.card].attachable; !attachable {
			h.fails(402, c.code, "POST", "/v1/payment_methods/"+c.card+"/attach", "customer", customer)
		}
	}
}

func TestBlockedCardSaysSoOnItsCharge(t *testing.T) {
	h := newHarness(t, t.TempDir())
	status, out := h.pay("pm_card_radarBlock")
	id, _ := field(out, "error", "charge").(string)
	if status != 402 || field(out, "error", "code") != "card_declined" {
		t.Fatalf("%d %v", status, out)
	}
	if charge := h.ok("GET", "/v1/charges/"+id); field(charge, "outcome", "type") != "blocked" || field(charge, "outcome", "risk_level") != "highest" {
		t.Fatalf("charge: %v", charge)
	}
}

func TestSucceedingCards(t *testing.T) {
	h := newHarness(t, t.TempDir())
	for card, brand := range map[string]string{"pm_card_visa": "visa", "pm_card_discover": "discover", "pm_card_jcb": "jcb", "pm_card_gb_mastercard": "mastercard",
		"pm_card_threeDSecureOptional": "visa", "pm_card_amex_threeDSecureNotSupported": "amex", "pm_card_riskLevelElevated": "visa",
		"pm_card_avsLine1Fail": "visa", "pm_card_avsUnchecked": "visa"} {
		if pi := h.paid(card); pi["status"] != "succeeded" {
			t.Errorf("%s: %v", card, pi)
		}
		if pm := h.ok("GET", "/v1/payment_methods/"+card); field(pm, "card", "brand") != brand {
			t.Errorf("%s: %v", card, pm)
		}
	}
}

func TestUnknownPaymentMethodIsRefused(t *testing.T) {
	h := newHarness(t, t.TempDir())
	for _, pm := range []string{"pm_made_up", "pm_card_made_up", "card_1"} {
		e := h.fails(400, "resource_missing", "POST", "/v1/payment_intents", "amount", "5", "currency", "usd", "payment_method", pm)
		if e["param"] != "payment_method" || e["message"] != "No such PaymentMethod: '"+pm+"'" {
			t.Errorf("%s: %v", pm, e)
		}
	}
	h.fails(404, "resource_missing", "GET", "/v1/payment_methods/pm_card_made_up")
	if e := h.fails(400, "", "POST", "/v1/payment_intents", "amount", "5", "currency", "usd", "payment_method", "pm_card_createDispute"); !strings.Contains(e["message"].(string), "does not support") || !strings.Contains(e["message"].(string), "pm_card_visa") {
		t.Errorf("a card the fake can't simulate: %v", e)
	}
	if got := ids(h.ok("GET", "/v1/payment_intents")); got != "" {
		t.Errorf("the refused requests left %s", got)
	}
	pi := h.ok("POST", "/v1/payment_intents", "amount", "5", "currency", "usd")["id"].(string)
	h.fails(400, "resource_missing", "POST", "/v1/payment_intents/"+pi+"/confirm", "payment_method", "pm_made_up")
	h.wantEvents("refused", "")
}

func TestThreeDSecure(t *testing.T) {
	h := newHarness(t, t.TempDir())
	back := "https://shop.example/done?order=7"
	for _, c := range []struct{ card, outcome, status, code, events string }{
		{"pm_card_authenticationRequired", "", "succeeded", "", "payment_intent.succeeded"},
		{"pm_card_threeDSecure2Required", "?outcome=success", "succeeded", "", "payment_intent.succeeded"},
		{"pm_card_authenticationRequiredOnSetup", "?outcome=fail", "requires_payment_method", "payment_intent_authentication_failure", "payment_intent.payment_failed"},
		{"pm_card_threeDSecureRequiredChargeDeclined", "", "requires_payment_method", "card_declined", "payment_intent.payment_failed"},
		{"pm_card_authenticationRequiredChargeDeclinedInsufficientFunds", "", "requires_payment_method", "card_declined", "payment_intent.payment_failed"},
	} {
		pi := h.paid(c.card, "return_url", back)
		id := pi["id"].(string)
		link, _ := field(pi, "next_action", "redirect_to_url", "url").(string)
		if pi["status"] != "requires_action" || pi["latest_charge"] != nil || field(pi, "next_action", "type") != "redirect_to_url" ||
			field(pi, "next_action", "redirect_to_url", "return_url") != back || link == "" {
			t.Fatalf("%s: %v", c.card, pi)
		}
		h.wantEvents(c.card, "payment_intent.requires_action")
		status, location := h.visit(link + c.outcome)
		u, err := url.Parse(location)
		if status != 303 || err != nil || u.Host != "shop.example" || u.Query().Get("order") != "7" ||
			u.Query().Get("payment_intent") != id || u.Query().Get("payment_intent_client_secret") != pi["client_secret"] {
			t.Fatalf("%s: %d %s", c.card, status, location)
		}
		pi = h.ok("GET", "/v1/payment_intents/"+id)
		code, _ := field(pi, "last_payment_error", "code").(string)
		if pi["status"] != c.status || code != c.code || pi["next_action"] != nil {
			t.Fatalf("%s after its 3D Secure page: %v", c.card, pi)
		}
		h.wantEvents(c.card, c.events)
		if status, _ := h.visit(link); status != 400 {
			t.Fatalf("%s: a second visit gave %d", c.card, status)
		}
	}
}

func TestThreeDSecureWithoutReturnURL(t *testing.T) {
	h := newHarness(t, t.TempDir())
	pi := h.paid("pm_card_authenticationRequired")
	link, _ := field(pi, "next_action", "use_stripe_sdk", "stripe_js").(string)
	if field(pi, "next_action", "type") != "use_stripe_sdk" || link == "" {
		t.Fatalf("next_action: %v", pi["next_action"])
	}
	if status, _ := h.visit(link); status != 200 {
		t.Fatalf("page: %d", status)
	}
	if pi = h.ok("GET", "/v1/payment_intents/"+pi["id"].(string)); pi["status"] != "succeeded" {
		t.Fatalf("after the page: %v", pi)
	}
	h.takeEvents()

	pi = h.paid("pm_card_authenticationRequired")
	if pi = h.ok("POST", "/v1/payment_intents/"+pi["id"].(string)+"/cancel"); pi["status"] != "canceled" || pi["next_action"] != nil {
		t.Fatalf("cancel: %v", pi)
	}
	h.wantEvents("cancel", "payment_intent.requires_action payment_intent.canceled")
}

func TestThreeDSecureWithNobodyThere(t *testing.T) {
	h := newHarness(t, t.TempDir())
	for param, decline := range map[string]string{"off_session": "authentication_required", "error_on_requires_action": "authentication_not_handled"} {
		status, out := h.pay("pm_card_authenticationRequired", param, "true")
		if status != 402 || field(out, "error", "code") != "authentication_required" || field(out, "error", "decline_code") != decline ||
			field(out, "error", "payment_intent", "status") != "requires_payment_method" {
			t.Fatalf("%s: %d %v", param, status, out)
		}
		h.wantEvents(param, "payment_intent.payment_failed")
	}
	if pi := h.paid("pm_card_authenticationRequiredSetupForOffSession", "off_session", "true"); pi["status"] != "succeeded" {
		t.Fatalf("a card already set up: %v", pi)
	}
	if pi := h.paid("pm_card_authenticationRequiredSetupForOffSession"); pi["status"] != "requires_action" {
		t.Fatalf("a card already set up, on session: %v", pi)
	}

	customer := h.ok("POST", "/v1/customers")["id"].(string)
	card := h.ok("POST", "/v1/payment_methods/pm_card_authenticationRequiredOnSetup/attach", "customer", customer)["id"].(string)
	pi := h.paid(card, "customer", customer, "setup_future_usage", "off_session", "return_url", "https://shop.example/")
	h.visit(field(pi, "next_action", "redirect_to_url", "url").(string))
	if pi := h.paid(card, "customer", customer, "off_session", "true"); pi["status"] != "succeeded" {
		t.Fatalf("a card set up by an earlier payment: %v", pi)
	}
}

func TestSubscriptionWaitsForItsFirstPayment(t *testing.T) {
	h := newHarness(t, t.TempDir())
	h.version = "2024-06-20"
	base, plus := h.seedPlans()
	_ = base
	h.takeEvents()
	for _, c := range []struct{ card, intent, events string }{
		{"pm_card_chargeCustomerFail", "requires_payment_method", "payment_intent.payment_failed invoice.payment_failed"},
		{"pm_card_authenticationRequired", "requires_action", "payment_intent.requires_action invoice.payment_action_required invoice.payment_failed"},
	} {
		customer := h.ok("POST", "/v1/customers")["id"].(string)
		h.ok("POST", "/v1/customers/"+customer, "invoice_settings[default_payment_method]", c.card)
		params := []string{"customer", customer, "items[0][price]", plus["id"].(string)}
		h.fails(402, "", "POST", "/v1/subscriptions", append(params, "payment_behavior", "error_if_incomplete")...)
		if got := ids(h.ok("GET", "/v1/subscriptions", "customer", customer)); got != "" {
			t.Fatalf("%s: error_if_incomplete created %s", c.card, got)
		}
		sub := h.ok("POST", "/v1/subscriptions", append(params, "expand[]", "latest_invoice.payment_intent")...)
		inv := sub["latest_invoice"].(map[string]any)
		intent := inv["payment_intent"].(map[string]any)
		if sub["status"] != "incomplete" || inv["status"] != "open" || inv["paid"] != false || jsonInt(inv["amount_paid"]) != 0 ||
			inv["amount_remaining"] != inv["amount_due"] || intent["status"] != c.intent {
			t.Fatalf("%s: %v", c.card, sub)
		}
		h.wantEvents(c.card, "customer.subscription.created "+c.events)
		if c.intent == "requires_action" {
			h.visit(field(intent, "next_action", "use_stripe_sdk", "stripe_js").(string))
		} else {
			h.ok("POST", "/v1/payment_intents/"+intent["id"].(string)+"/confirm", "payment_method", "pm_card_visa")
		}
		if sub = h.ok("GET", "/v1/subscriptions/"+sub["id"].(string), "expand[]", "latest_invoice"); sub["status"] != "active" ||
			field(sub, "latest_invoice", "status") != "paid" || field(sub, "latest_invoice", "amount_paid") != inv["amount_due"] {
			t.Fatalf("%s once paid: %v", c.card, sub)
		}
		h.wantEvents(c.card, "payment_intent.succeeded customer.subscription.updated invoice.paid invoice.payment_succeeded")
	}
}

func TestManualCapture(t *testing.T) {
	h := newHarness(t, t.TempDir())
	hold := func(params ...string) map[string]any {
		t.Helper()
		pi := h.paid("pm_card_visa", append([]string{"capture_method", "manual"}, params...)...)
		if pi["status"] != "requires_capture" || jsonInt(pi["amount_capturable"]) != 1000 || jsonInt(pi["amount_received"]) != 0 {
			t.Fatalf("hold: %v", pi)
		}
		h.wantEvents("hold", "payment_intent.amount_capturable_updated")
		return pi
	}
	available := func() int64 {
		return jsonInt(h.ok("GET", "/v1/balance")["available"].([]any)[0].(map[string]any)["amount"])
	}

	pi := hold()
	id := pi["id"].(string)
	if ch := h.ok("GET", "/v1/charges/"+pi["latest_charge"].(string)); ch["captured"] != false || ch["paid"] != true || jsonInt(ch["amount_captured"]) != 0 {
		t.Fatalf("held charge: %v", ch)
	}
	if got := available(); got != 0 {
		t.Fatalf("balance while held: %d", got)
	}
	h.fails(400, "charge_not_refundable", "POST", "/v1/refunds", "payment_intent", id)
	h.fails(400, "payment_intent_unexpected_state", "POST", "/v1/payment_intents/"+id+"/confirm")
	h.fails(400, "payment_intent_unexpected_state", "POST", "/v1/payment_intents/"+id, "amount", "2000")
	h.fails(400, "amount_too_large", "POST", "/v1/payment_intents/"+id+"/capture", "amount_to_capture", "1001")
	h.fails(400, "parameter_invalid_integer", "POST", "/v1/payment_intents/"+id+"/capture", "amount_to_capture", "0")
	h.fails(400, "", "POST", "/v1/payment_intents/"+id+"/capture", "final_capture", "false")
	h.wantEvents("refused", "")
	pi = h.ok("POST", "/v1/payment_intents/"+id+"/capture")
	if pi["status"] != "succeeded" || jsonInt(pi["amount_capturable"]) != 0 || jsonInt(pi["amount_received"]) != 1000 {
		t.Fatalf("capture: %v", pi)
	}
	h.wantEvents("capture", "charge.captured payment_intent.succeeded")
	h.fails(400, "payment_intent_unexpected_state", "POST", "/v1/payment_intents/"+id+"/capture")
	h.fails(400, "payment_intent_unexpected_state", "POST", "/v1/payment_intents/"+id+"/cancel")

	pi = h.ok("POST", "/v1/payment_intents/"+hold()["id"].(string)+"/capture", "amount_to_capture", "700")
	ch := h.ok("GET", "/v1/charges/"+pi["latest_charge"].(string))
	if jsonInt(pi["amount"]) != 1000 || jsonInt(pi["amount_received"]) != 700 || ch["captured"] != true ||
		jsonInt(ch["amount_captured"]) != 700 || jsonInt(ch["amount_refunded"]) != 0 || ch["refunded"] != false {
		t.Fatalf("partial capture: %v %v", pi, ch)
	}
	if got := available(); got != 1700 {
		t.Fatalf("balance: %d", got)
	}
	h.fails(400, "amount_too_large", "POST", "/v1/refunds", "charge", ch["id"].(string), "amount", "701")
	h.wantEvents("partial capture", "charge.captured payment_intent.succeeded")
	h.ok("POST", "/v1/refunds", "charge", ch["id"].(string))
	if ch = h.ok("GET", "/v1/charges/"+ch["id"].(string)); jsonInt(ch["amount_refunded"]) != 700 || ch["refunded"] != true {
		t.Fatalf("refund after a partial capture: %v", ch)
	}
	h.takeEvents()

	pi = hold("payment_method_options[card][capture_method]", "manual")
	pi = h.ok("POST", "/v1/payment_intents/"+pi["id"].(string)+"/cancel", "cancellation_reason", "abandoned")
	ch = h.ok("GET", "/v1/charges/"+pi["latest_charge"].(string))
	if pi["status"] != "canceled" || jsonInt(pi["amount_capturable"]) != 0 || pi["canceled_at"] == nil || pi["cancellation_reason"] != "abandoned" ||
		ch["refunded"] != false || ch["captured"] != false || jsonInt(ch["amount_refunded"]) != 0 || jsonInt(ch["amount_captured"]) != 0 {
		t.Fatalf("cancel: %v %v", pi, ch)
	}
	h.wantEvents("cancel", "payment_intent.canceled")
	h.fails(400, "charge_not_refundable", "POST", "/v1/refunds", "charge", ch["id"].(string))
	h.fails(400, "payment_intent_unexpected_state", "POST", "/v1/payment_intents/"+pi["id"].(string)+"/capture")
	if got := available(); got != 1000 {
		t.Fatalf("balance after a cancelled hold: %d", got)
	}

	unpaid := h.ok("POST", "/v1/payment_intents", "amount", "5", "currency", "usd", "capture_method", "manual")["id"].(string)
	h.fails(400, "payment_intent_unexpected_state", "POST", "/v1/payment_intents/"+unpaid+"/capture")

	pi = h.paid("pm_card_authenticationRequired", "capture_method", "manual", "return_url", "https://shop.example/")
	h.visit(field(pi, "next_action", "redirect_to_url", "url").(string))
	if pi = h.ok("GET", "/v1/payment_intents/"+pi["id"].(string)); pi["status"] != "requires_capture" {
		t.Fatalf("a hold after 3D Secure: %v", pi)
	}
}

func TestManualCaptureMovesConnectMoneyOnCapture(t *testing.T) {
	h := newHarness(t, t.TempDir())
	account := h.ok("POST", "/v1/accounts", "type", "standard")["id"].(string)
	h.takeEvents()
	hold := func() string {
		return h.paid("pm_card_visa", "capture_method", "manual", "transfer_data[destination]", account, "application_fee_amount", "300")["id"].(string)
	}
	id := hold()
	if got := ids(h.ok("GET", "/v1/transfers")); got != "" {
		t.Fatalf("a hold made the transfer %s", got)
	}
	h.takeEvents()
	h.ok("POST", "/v1/payment_intents/"+id+"/capture", "amount_to_capture", "400", "application_fee_amount", "100")
	h.wantEvents("capture", "charge.captured payment_intent.succeeded transfer.created application_fee.created")
	h.ok("POST", "/v1/payment_intents/"+hold()+"/capture", "amount_to_capture", "200")
	var got [][2]int64
	transfers := h.ok("GET", "/v1/transfers")["data"].([]any)
	fees := h.ok("GET", "/v1/application_fees")["data"].([]any)
	for i := range transfers {
		got = append(got, [2]int64{jsonInt(transfers[i].(map[string]any)["amount"]), jsonInt(fees[i].(map[string]any)["amount"])})
	}
	if len(got) != 2 || got[1] != [2]int64{400, 100} || got[0] != [2]int64{200, 200} {
		t.Fatalf("transfers and fees, newest first: %v", got)
	}
}

func TestStateFromBeforeThesePaymentsStillOpens(t *testing.T) {
	dir := t.TempDir()
	old, err := os.ReadFile("testdata/state-before-captures.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stripe.json"), old, 0o644); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, dir)
	list := h.ok("GET", "/v1/payment_intents", "limit", "100")["data"].([]any)
	seen := map[string]bool{}
	for _, raw := range list {
		pi := raw.(map[string]any)
		id, status := pi["id"].(string), pi["status"].(string)
		seen[status] = true
		h.ok("GET", "/v1/payment_intents/"+id, "expand[]", "payment_method")
		switch status {
		case "succeeded":
			if e := h.ok("POST", "/v1/refunds", "payment_intent", id, "amount", "1"); e["status"] != "succeeded" {
				t.Fatalf("refund of an old payment: %v", e)
			}
		case "requires_payment_method", "requires_confirmation":
			if pi := h.ok("POST", "/v1/payment_intents/"+id+"/confirm", "payment_method", "pm_card_visa", "capture_method", "manual"); pi["status"] != "requires_capture" {
				t.Fatalf("hold on an old intent: %v", pi)
			}
			h.ok("POST", "/v1/payment_intents/"+id+"/capture")
		}
	}
	if !seen["succeeded"] || !seen["requires_payment_method"] || !seen["requires_confirmation"] || !seen["canceled"] {
		t.Fatalf("the old state should hold every status the fake had: %v", seen)
	}
	sub := h.ok("GET", "/v1/subscriptions")["data"].([]any)[0].(map[string]any)
	h.ok("POST", "/v1/subscriptions/"+sub["id"].(string), "trial_end", "now")
	h.takeEvents()
	h.paid("pm_card_visa")
	if events := h.takeEvents(); len(events) != 0 && events[0]["api_version"] != unknownStateVersion {
		t.Fatalf("event version: %v", events[0])
	}
}

func TestUpdatedPaymentMethodIsUsed(t *testing.T) {
	h := newHarness(t, t.TempDir())
	pi := h.ok("POST", "/v1/payment_intents", "amount", "500", "currency", "usd", "payment_method", "pm_card_visa", "automatic_payment_methods[enabled]", "true", "automatic_payment_methods[allow_redirects]", "never")["id"].(string)
	h.fails(400, "resource_missing", "POST", "/v1/payment_intents/"+pi, "payment_method", "pm_nope")
	h.ok("POST", "/v1/payment_intents/"+pi, "payment_method", "pm_card_visa_chargeDeclined")
	h.fails(402, "card_declined", "POST", "/v1/payment_intents/"+pi+"/confirm")
	if got := h.ok("POST", "/v1/payment_intents/"+pi, "payment_method", "pm_card_visa"); got["status"] != "requires_confirmation" {
		t.Fatalf("updated: %v", got)
	}
	if got := h.ok("POST", "/v1/payment_intents/"+pi+"/confirm"); got["status"] != "succeeded" {
		t.Fatalf("confirmed: %v", got)
	}
	h.fails(400, "payment_intent_unexpected_state", "POST", "/v1/payment_intents/"+pi, "payment_method", "pm_card_visa")
}

func TestOptionsInsidePaymentMethodOptions(t *testing.T) {
	h := newHarness(t, t.TempDir())
	if pi := h.paid("pm_card_visa", "payment_method_options[card][capture_method]", "manual"); pi["status"] != "requires_capture" {
		t.Fatalf("capture_method for cards only: %v", pi)
	}
	for _, ask := range []string{"any", "challenge"} {
		if pi := h.paid("pm_card_threeDSecureOptional", "payment_method_options[card][request_three_d_secure]", ask); pi["status"] != "requires_action" {
			t.Fatalf("request_three_d_secure=%s: %v", ask, pi)
		}
	}
	if pi := h.paid("pm_card_threeDSecureOptional", "payment_method_options[card][request_three_d_secure]", "automatic"); pi["status"] != "succeeded" {
		t.Fatalf("request_three_d_secure=automatic: %v", pi)
	}
}

func TestFirstSubscriptionPaymentOffSession(t *testing.T) {
	h := newHarness(t, t.TempDir())
	_, plus := h.seedPlans()
	customer := h.ok("POST", "/v1/customers")["id"].(string)
	h.takeEvents()
	for _, c := range [][3]string{
		{"true", "active", "customer.subscription.created payment_intent.succeeded invoice.paid invoice.payment_succeeded"},
		{"false", "incomplete", "customer.subscription.created payment_intent.requires_action invoice.payment_action_required invoice.payment_failed"},
	} {
		off, want := c[0], c[1]
		sub := h.ok("POST", "/v1/subscriptions", "customer", customer, "items[0][price]", plus["id"].(string),
			"default_payment_method", "pm_card_authenticationRequiredSetupForOffSession", "off_session", off)
		if sub["status"] != want {
			t.Errorf("off_session=%s: %v, want %s", off, sub["status"], want)
		}
		h.wantEvents("off_session="+off, c[2])
	}
}

func TestSubscriptionUpdateThatCannotBePaid(t *testing.T) {
	const unpaid = "customer.subscription.updated payment_intent.payment_failed invoice.payment_failed"
	const waiting = "customer.subscription.updated payment_intent.requires_action invoice.payment_action_required invoice.payment_failed"
	const paid = "customer.subscription.updated payment_intent.succeeded invoice.paid invoice.payment_succeeded"
	const paidLater = "payment_intent.succeeded customer.subscription.updated invoice.paid invoice.payment_succeeded"
	for _, trial := range []bool{false, true} {
		for _, c := range []struct{ old, card, status, intent, events string }{
			{"pm_card_visa", "pm_card_chargeCustomerFail", "past_due", "requires_payment_method", unpaid},
			{"pm_card_visa", "pm_card_authenticationRequired", "past_due", "requires_action", waiting},
			{"pm_card_chargeCustomerFail", "", "past_due", "requires_payment_method", unpaid},
			{"pm_card_chargeCustomerFail", "pm_card_visa", "active", "succeeded", paid},
		} {
			h := newHarness(t, t.TempDir())
			h.version = "2024-06-20"
			_, plus := h.seedPlans()
			dear := h.ok("POST", "/v1/prices", "product", plus["product"].(string), "unit_amount", "5000", "currency", "usd", "recurring[interval]", "month")["id"].(string)
			customer := h.ok("POST", "/v1/customers")["id"].(string)
			create := []string{"customer", customer, "items[0][price]", plus["id"].(string), "default_payment_method", "pm_card_visa"}
			if trial {
				create = append(create, "trial_period_days", "7")
			}
			sub := h.ok("POST", "/v1/subscriptions", create...)
			path := "/v1/subscriptions/" + sub["id"].(string)
			h.ok("POST", path, "default_payment_method", c.old)
			update := []string{"trial_end", "now"}
			if !trial {
				item := field(sub, "items", "data").([]any)[0].(map[string]any)["id"].(string)
				update = []string{"items[0][id]", item, "items[0][price]", dear, "proration_behavior", "always_invoice"}
			}
			if c.card != "" {
				update = append(update, "default_payment_method", c.card)
			}
			before := h.ok("GET", path)
			h.takeEvents()
			if c.status == "past_due" {
				h.fails(402, "", "POST", path, append(update, "payment_behavior", "error_if_incomplete")...)
				if after := h.ok("GET", path); !equalJSON(before, after) {
					t.Fatalf("error_if_incomplete changed the subscription: %v", after)
				}
				h.wantEvents("error_if_incomplete", "")
			}
			got := h.ok("POST", path, append(update, "expand[]", "latest_invoice.payment_intent")...)
			inv := got["latest_invoice"].(map[string]any)
			intent := inv["payment_intent"].(map[string]any)
			open := c.status == "past_due"
			if got["status"] != c.status || intent["status"] != c.intent || (inv["status"] == "open") != open || inv["paid"] == open || (jsonInt(inv["amount_paid"]) == 0) != open {
				t.Fatalf("trial %v, %+v: %v", trial, c, got)
			}
			h.wantEvents(c.card, c.events)
			if !open {
				continue
			}
			item := field(got, "items", "data").([]any)[0].(map[string]any)["id"].(string)
			h.fails(400, "", "POST", path, "items[0][id]", item, "items[0][quantity]", "2", "proration_behavior", "always_invoice")
			h.ok("POST", "/v1/payment_intents/"+intent["id"].(string)+"/confirm", "payment_method", "pm_card_visa")
			if got = h.ok("GET", path, "expand[]", "latest_invoice"); got["status"] != "active" || field(got, "latest_invoice", "status") != "paid" {
				t.Fatalf("once paid: %v", got)
			}
			h.wantEvents("once paid", paidLater)
		}
	}
}

func TestInvoiceIsPaidWhenItsHoldIsCaptured(t *testing.T) {
	h := newHarness(t, t.TempDir())
	h.version = "2024-06-20"
	_, plus := h.seedPlans()
	customer := h.ok("POST", "/v1/customers")["id"].(string)
	sub := h.ok("POST", "/v1/subscriptions", "customer", customer, "items[0][price]", plus["id"].(string),
		"default_payment_method", "pm_card_chargeCustomerFail", "expand[]", "latest_invoice")
	path := "/v1/payment_intents/" + field(sub, "latest_invoice", "payment_intent").(string)
	h.ok("POST", path+"/confirm", "payment_method", "pm_card_visa", "capture_method", "manual")
	if got := h.ok("GET", "/v1/subscriptions/"+sub["id"].(string)); got["status"] != "incomplete" {
		t.Fatalf("held: %v", got["status"])
	}
	if e := h.fails(400, "", "POST", path+"/capture", "amount_to_capture", "300"); !strings.Contains(e["message"].(string), "doppel's fake Stripe does not support") {
		t.Fatalf("part of an invoice's payment: %v", e)
	}
	if pi := h.ok("GET", path); pi["status"] != "requires_capture" {
		t.Fatalf("the refused capture changed the payment: %v", pi)
	}
	h.ok("POST", path+"/capture")
	if got := h.ok("GET", "/v1/subscriptions/"+sub["id"].(string)); got["status"] != "active" {
		t.Fatalf("captured: %v", got["status"])
	}
}
