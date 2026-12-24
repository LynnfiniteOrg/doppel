package stripe

import (
	"fmt"
	"net/url"
)

const (
	returnURLKey = hidden + "return_url"
	invoiceKey   = hidden + "invoice"
	authPagePath = "/3d_secure/"
)

func intentState(pi object, action string) *apiError {
	return fail(400, "invalid_request_error", "payment_intent_unexpected_state", "",
		fmt.Sprintf("This PaymentIntent could not be %s because it has a status of %s.", action, pi["status"]))
}

func unconfirmed(pi object) bool {
	s := pi["status"]
	return s == "requires_payment_method" || s == "requires_confirmation" || s == "requires_action"
}

func paymentOptions(p map[string]any) (object, *apiError) {
	out := object{}
	method, err := oneOf(p, "capture_method", "automatic", "automatic_async", "manual")
	if err != nil {
		return nil, err
	}
	if method != "" {
		out["capture_method"] = method
	}
	if usage := str(p, "setup_future_usage"); usage != "" {
		out["setup_future_usage"] = usage
	}
	card := mapParam(mapParam(p, "payment_method_options"), "card")
	kept := object{}
	for _, k := range []string{"capture_method", "request_three_d_secure"} {
		if v := str(card, k); v != "" {
			kept[k] = v
		}
	}
	if v, ok := kept["capture_method"]; ok && v != "manual" {
		return nil, fail(400, "invalid_request_error", "", "payment_method_options[card][capture_method]",
			"Invalid payment_method_options[card][capture_method]: must be manual")
	}
	if len(kept) > 0 {
		out["payment_method_options"] = object{"card": kept}
	}
	if link := str(p, "return_url"); link != "" {
		if u, err := url.Parse(link); err != nil || u.Scheme == "" {
			return nil, fail(400, "invalid_request_error", "url_invalid", "return_url", "Not a valid URL")
		}
		out[returnURLKey] = link
	}
	return out, nil
}

func cardOption(pi object, key string) string {
	return str(mapParam(mapParam(pi, "payment_method_options"), "card"), key)
}

func manualCapture(pi object) bool {
	return pi["capture_method"] == "manual" || cardOption(pi, "capture_method") == "manual"
}

func offSession(p map[string]any) bool {
	v := str(p, "off_session")
	return v != "" && v != "false" || p["off_session"] == true
}

func (f *Fake) confirmIntent(id string, p map[string]any) (object, *apiError) {
	pi, err := f.get("pi", "payment_intent", id)
	if err != nil {
		return nil, err
	}
	if !unconfirmed(pi) {
		return nil, fail(400, "invalid_request_error", "payment_intent_unexpected_state", "",
			fmt.Sprintf("This PaymentIntent's status is %s, so it cannot be confirmed.", pi["status"]))
	}
	pm := str(p, "payment_method")
	if pm == "" {
		pm, _ = pi["payment_method"].(string)
	}
	if pm == "" {
		return nil, invalid("payment_method", "You must provide a payment method to confirm this PaymentIntent.")
	}
	card, stored, err := f.cardFor(pm, "payment_method")
	if err != nil {
		return nil, err
	}
	options, err := paymentOptions(p)
	if err != nil {
		return nil, err
	}
	stopOnAction, _, err := boolParam(p, "error_on_requires_action")
	if err != nil {
		return nil, err
	}
	for k, v := range options {
		pi[k] = v
	}
	pi["payment_method"] = pm
	requested := cardOption(pi, "request_three_d_secure")
	if !card.needsAuth(stored, offSession(p), requested == "any" || requested == "challenge") {
		return f.chargeIntent(pi, card)
	}
	switch {
	case stopOnAction:
		return nil, f.failIntent(pi, cardError("authentication_required", "authentication_not_handled", authFlagNotice))
	case offSession(p):
		return nil, f.failIntent(pi, cardError("authentication_required", "authentication_required", authNeededNotice))
	}
	pi["status"] = "requires_action"
	pi["last_payment_error"] = nil
	pi["next_action"] = object{"type": "use_stripe_sdk", "use_stripe_sdk": object{"type": "three_d_secure_redirect"}}
	if link := str(pi, returnURLKey); link != "" {
		pi["next_action"] = object{"type": "redirect_to_url", "redirect_to_url": object{"return_url": link}}
	}
	f.versions.created = append(f.versions.created, id)
	f.emit("payment_intent.requires_action", pi)
	f.invoiceUnpaid(pi)
	return pi, nil
}

func (f *Fake) renderIntent(out object) {
	next := mapParam(out, "next_action")
	link := f.baseURL() + authPagePath + out["id"].(string)
	if to := mapParam(next, "redirect_to_url"); to != nil {
		to["url"] = link
	} else if sdk := mapParam(next, "use_stripe_sdk"); sdk != nil {
		sdk["stripe_js"] = link
	}
}

func (f *Fake) failIntent(pi, failure object) *apiError {
	pi["status"] = "requires_payment_method"
	pi["next_action"] = nil
	pi["last_payment_error"] = failure
	f.emit("payment_intent.payment_failed", pi)
	f.invoiceUnpaid(pi)
	body := copyValue(failure).(object)
	body["payment_intent"] = pi
	return &apiError{status: 402, body: object{"error": body}}
}

func (f *Fake) chargeIntent(pi object, card testCard) (object, *apiError) {
	amount := jsonInt(pi["amount"])
	held := manualCapture(pi)
	charge := object{
		"id": f.newID("ch"), "object": "charge", "amount": amount, "amount_captured": amount, "amount_refunded": int64(0),
		"currency": pi["currency"], "paid": true, "captured": true, "refunded": false, "status": "succeeded",
		"payment_intent": pi["id"], "payment_method": pi["payment_method"], "created": f.now(), "livemode": false,
		"metadata": pi["metadata"],
	}
	if outcome := card.outcome(); outcome != nil {
		charge["outcome"] = outcome
	}
	f.data.Objects[charge["id"].(string)] = charge
	pi["latest_charge"] = charge["id"]
	if card.declines() {
		charge["paid"], charge["captured"], charge["status"], charge["amount_captured"] = false, false, "failed", int64(0)
		failure := card.failure()
		charge["failure_code"], charge["failure_message"] = failure["code"], failure["message"]
		failure["charge"] = charge["id"]
		return nil, f.failIntent(pi, failure)
	}
	pi["next_action"] = nil
	pi["last_payment_error"] = nil
	if held {
		charge["captured"], charge["amount_captured"] = false, int64(0)
		pi["status"] = "requires_capture"
		pi["amount_capturable"] = amount
		f.emit("payment_intent.amount_capturable_updated", pi)
		return pi, nil
	}
	pi["status"] = "succeeded"
	pi["amount_received"] = amount
	f.emit("payment_intent.succeeded", pi)
	f.chargeConnect(pi, charge)
	f.invoicePaid(pi)
	return pi, nil
}

var captureSpec = spec{"amount_to_capture": nil, "application_fee_amount": nil, "final_capture": nil, "metadata": free,
	"statement_descriptor": nil, "statement_descriptor_suffix": nil, "transfer_data": spec{"amount": nil}}

func (f *Fake) captureIntent(id string, p map[string]any) (object, *apiError) {
	pi, err := f.get("pi", "payment_intent", id)
	if err != nil {
		return nil, err
	}
	if err := check(p, captureSpec); err != nil {
		return nil, err
	}
	if pi["status"] != "requires_capture" {
		return nil, intentState(pi, "captured")
	}
	if final, set, err := boolParam(p, "final_capture"); err != nil {
		return nil, err
	} else if set && !final {
		return nil, unsupportedValue("final_capture", "false")
	}
	held := jsonInt(pi["amount_capturable"])
	amount, set, err := intParam(p, "amount_to_capture")
	if err != nil {
		return nil, err
	}
	if !set {
		amount = held
	}
	if amount < 1 {
		return nil, fail(400, "invalid_request_error", "parameter_invalid_integer", "amount_to_capture", "This value must be greater than or equal to 1.")
	}
	if amount > held {
		return nil, fail(400, "invalid_request_error", "amount_too_large", "amount_to_capture",
			fmt.Sprintf("The amount to capture (%d) is greater than the amount that can be captured (%d).", amount, held))
	}
	if amount < held && f.openInvoice(pi) != nil {
		return nil, fail(400, "invalid_request_error", "", "amount_to_capture",
			"doppel's fake Stripe does not support capturing part of an invoice's payment; capture all of it or cancel it")
	}
	changes, err := f.captureConnect(pi, p)
	if err != nil {
		return nil, err
	}
	for k, v := range changes {
		pi[k] = v
	}
	for _, k := range []string{"statement_descriptor", "statement_descriptor_suffix"} {
		if v := str(p, k); v != "" {
			pi[k] = v
		}
	}
	mergeMetadata(pi, p)
	charge := f.data.Objects[pi["latest_charge"].(string)]
	charge["captured"], charge["amount_captured"] = true, amount
	held -= amount
	pi["status"] = "succeeded"
	pi["amount_capturable"], pi["amount_received"] = int64(0), amount
	f.emit("charge.captured", charge)
	f.releaseHold(charge, held)
	f.emit("payment_intent.succeeded", pi)
	f.chargeConnect(pi, charge)
	f.invoicePaid(pi)
	return pi, nil
}

func (f *Fake) captureConnect(pi object, p map[string]any) (object, *apiError) {
	td := mapParam(p, "transfer_data")
	if p["application_fee_amount"] == nil && td == nil {
		return nil, nil
	}
	want := map[string]any{"application_fee_amount": pi["application_fee_amount"]}
	if v, ok := p["application_fee_amount"]; ok {
		want["application_fee_amount"] = v
	}
	if want["application_fee_amount"] == nil {
		delete(want, "application_fee_amount")
	}
	existing := mapParam(pi, "transfer_data")
	if td != nil && existing == nil {
		return nil, fail(400, "invalid_request_error", "", "transfer_data", "This PaymentIntent was created without transfer_data[destination], so transfer_data[amount] can't be set when capturing it.")
	}
	if existing != nil {
		merged := object{}
		for _, from := range []map[string]any{existing, td} {
			for k, v := range from {
				merged[k] = v
			}
		}
		want["transfer_data"] = merged
	}
	return f.intentConnect(want, "", 0)
}

func (f *Fake) cancelIntent(id string, p map[string]any) (object, *apiError) {
	pi, err := f.get("pi", "payment_intent", id)
	if err != nil {
		return nil, err
	}
	if s := pi["status"]; s == "succeeded" || s == "canceled" {
		return nil, fail(400, "invalid_request_error", "payment_intent_unexpected_state", "",
			fmt.Sprintf("You cannot cancel this PaymentIntent because it has a status of %s.", s))
	}
	held := pi["status"] == "requires_capture"
	pi["status"] = "canceled"
	pi["cancellation_reason"] = nullable(str(p, "cancellation_reason"))
	pi["canceled_at"] = f.now()
	pi["amount_capturable"], pi["next_action"] = int64(0), nil
	if charge := f.data.Objects[str(pi, "latest_charge")]; held && charge != nil {
		f.releaseHold(charge, jsonInt(charge["amount"]))
	}
	f.emit("payment_intent.canceled", pi)
	return pi, nil
}

func (f *Fake) authenticate(id string, q url.Values) (string, *apiError) {
	pi, err := f.get("pi", "payment_intent", id)
	if err != nil {
		return "", err
	}
	outcome := q.Get("outcome")
	if outcome != "" && outcome != "success" && outcome != "fail" {
		return "", fail(400, "invalid_request_error", "", "outcome",
			fmt.Sprintf("doppel's fake Stripe takes outcome=success or fail on a 3D Secure page, not %q", outcome))
	}
	if pi["status"] != "requires_action" {
		return "", intentState(pi, "authenticated")
	}
	card, stored, err := f.cardFor(str(pi, "payment_method"), "payment_method")
	if err != nil {
		return "", err
	}
	if outcome == "fail" {
		f.failIntent(pi, object{"type": "invalid_request_error", "code": "payment_intent_authentication_failure",
			"message": "The provided PaymentMethod has failed authentication. You can provide payment_method_data or a new PaymentMethod to attempt to fulfill this PaymentIntent again."})
	} else {
		if stored != nil && pi["customer"] != nil && pi["setup_future_usage"] == "off_session" {
			stored[cardSetUp] = true
		}
		f.chargeIntent(pi, card)
	}
	link := str(pi, returnURLKey)
	if link == "" {
		return "", nil
	}
	u, parseErr := url.Parse(link)
	if parseErr != nil {
		return "", fail(400, "invalid_request_error", "url_invalid", "return_url", "Not a valid URL")
	}
	added := url.Values{"payment_intent": {id}, "payment_intent_client_secret": {str(pi, "client_secret")}}.Encode()
	if u.RawQuery != "" {
		added = u.RawQuery + "&" + added
	}
	u.RawQuery = added
	return u.String(), nil
}

func (f *Fake) firstPayment(pm string, offSession bool) (*apiError, *apiError) {
	card, stored, err := f.cardFor(pm, "default_payment_method")
	if err != nil {
		return nil, err
	}
	switch {
	case card.needsAuth(stored, offSession, false):
		return &apiError{status: 402, body: object{"error": cardError("authentication_required", "authentication_required", authNeededNotice)}}, nil
	case card.declines():
		return &apiError{status: 402, body: object{"error": card.failure()}}, nil
	}
	return nil, nil
}

func holdInvoice(sub, inv, pi object, status string) {
	sub["status"] = status
	inv["status"], inv["paid"] = "open", false
	inv["amount_paid"], inv["amount_remaining"] = int64(0), inv["amount_due"]
	inv["status_transitions"].(map[string]any)["paid_at"] = nil
	pi[invoiceKey] = inv["id"]
}

func (f *Fake) openInvoice(pi object) object {
	inv := f.data.Objects[str(pi, invoiceKey)]
	if inv == nil || inv["status"] != "open" {
		return nil
	}
	return inv
}

func (f *Fake) invoiceUnpaid(pi object) {
	inv := f.openInvoice(pi)
	if inv == nil {
		return
	}
	inv["charge"] = pi["latest_charge"]
	if pi["status"] == "requires_action" {
		f.emit("invoice.payment_action_required", inv)
	}
	f.emit("invoice.payment_failed", inv)
}

func (f *Fake) invoicePaid(pi object) {
	inv := f.openInvoice(pi)
	if inv == nil {
		return
	}
	inv["status"], inv["paid"], inv["charge"] = "paid", true, pi["latest_charge"]
	inv["amount_paid"], inv["amount_remaining"] = inv["amount_due"], int64(0)
	inv["status_transitions"].(map[string]any)["paid_at"] = f.now()
	if sub := f.data.Objects[str(inv, "subscription")]; sub != nil && (sub["status"] == "incomplete" || sub["status"] == "past_due") {
		before := f.views(sub)
		sub["status"] = "active"
		f.emitChange("customer.subscription.updated", sub, before)
	}
	f.emit("invoice.paid", inv)
	f.emit("invoice.payment_succeeded", inv)
}
