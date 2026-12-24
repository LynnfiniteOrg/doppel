package stripe

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

const (
	endive          = "2026-09-30.endive"
	mayRedirectKey  = hidden + "may_redirect"
	chosenLaterKey  = hidden + "methods_chosen_later"
	billingModeKey  = hidden + "billing_mode"
	releasedKey     = hidden + "released"
	sessionKey      = hidden + "checkout_session"
	listTotalKey    = hidden + "total"
	returnURLNotice = "This PaymentIntent is configured to accept payment methods enabled in your Dashboard. Because some of these payment methods might redirect your customer off of your page, you must provide a `return_url`. If you don't want to accept redirect-based payment methods, set `automatic_payment_methods[enabled]` to `true` and `automatic_payment_methods[allow_redirects]` to `never` when creating Setup Intents and Payment Intents."
)

func (f *Fake) since(version string) bool {
	return f.versions.request.shape == "" || f.versions.request.shape >= version
}

func unknownParam(name string) *apiError {
	return fail(400, "invalid_request_error", "parameter_unknown", name, fmt.Sprintf("Received unknown parameter: %s", name))
}

func (f *Fake) adaptParams(method, path string, p map[string]any) *apiError {
	if method != "POST" {
		return nil
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 2 {
		return nil
	}
	switch strings.Join(parts[1:min(len(parts), 3)], "/") {
	case "checkout/sessions":
		if len(parts) == 3 {
			return f.adaptSession(p)
		}
		return nil
	}
	switch parts[1] {
	case "products":
		return f.adaptProduct(p)
	case "customers":
		if len(parts) <= 3 {
			for _, k := range []string{"coupon", "promotion_code"} {
				if v, ok := p[k]; ok && f.since(basil) {
					return unknownParam(k)
				} else if ok && v != "" {
					return unsupportedValue(k, fmt.Sprint(v))
				}
			}
		}
	case "subscriptions":
		return f.adaptSubscription(p)
	case "payment_intents":
		return f.adaptIntent(p)
	}
	return nil
}

func (f *Fake) adaptProduct(p map[string]any) *apiError {
	v, ok := p["features"]
	if !ok || f.since(v2024Apr) {
		return nil
	}
	if _, both := p["marketing_features"]; both {
		return onlyOne("features", "features, marketing_features")
	}
	p["marketing_features"] = v
	delete(p, "features")
	return nil
}

func onlyOne(param, names string) *apiError {
	return fail(400, "invalid_request_error", "", param, fmt.Sprintf("You may only specify one of these parameters: %s.", names))
}

func (f *Fake) adaptSubscription(p map[string]any) *apiError {
	if _, ok := p["coupon"]; !ok {
		return nil
	}
	if f.since(basil) {
		return unknownParam("coupon")
	}
	if _, both := p["discounts"]; both {
		return onlyOne("coupon", "coupon, discounts")
	}
	return nil
}

func (f *Fake) adaptSession(p map[string]any) *apiError {
	if items := mapParam(p, "subscription_data")["items"]; items != nil && f.since(v2022Aug) {
		return unknownParam("subscription_data[items]")
	}
	switch ui := str(p, "ui_mode"); {
	case ui == "hosted_page":
		p["ui_mode"] = "hosted"
	case slices.Contains([]string{"hosted", "embedded", "custom"}, ui) && f.since(dahlia):
		return fail(400, "invalid_request_error", "parameter_invalid_string", "ui_mode", "Invalid ui_mode: must be one of elements, embedded_page, form, or hosted_page")
	}
	if _, ok := p["payment_method_types"]; ok && f.since(endive) {
		return typesGone()
	}
	return allowedTypes(p)
}

func typesGone() *apiError {
	return fail(400, "invalid_request_error", "payment_method_types_no_longer_supported", "payment_method_types",
		"The `payment_method_types` parameter is no longer supported. Use dynamic payment methods, or `allowed_payment_method_types` to choose the types you accept.")
}

func allowedTypes(p map[string]any) *apiError {
	allowed, ok := p["allowed_payment_method_types"]
	if !ok {
		return nil
	}
	if err := checkoutStringList(allowed, "allowed_payment_method_types"); err != nil {
		return err
	}
	if !contains(strings_(allowed), "card") {
		return unsupportedValue("allowed_payment_method_types", strings.Join(strings_(allowed), ", "))
	}
	return nil
}

func (f *Fake) adaptIntent(p map[string]any) *apiError {
	if _, ok := p["payment_method_types"]; ok && f.since(endive) {
		return typesGone()
	}
	return allowedTypes(p)
}

func automaticMethods(f *Fake, p map[string]any) object {
	given := mapParam(p, "automatic_payment_methods")
	on := str(given, "enabled") == "true"
	if given == nil {
		on = f.since(v2023Aug) && p["payment_method_types"] == nil && p["allowed_payment_method_types"] == nil
	}
	if !on {
		return nil
	}
	redirects := str(given, "allow_redirects")
	if redirects == "" {
		redirects = "always"
	}
	return object{"enabled": true, "allow_redirects": redirects}
}

func (f *Fake) requestIntent(p map[string]any) (object, *apiError) {
	automatic := automaticMethods(f, p)
	amount, _ := integer(p["amount"])
	if automatic != nil {
		p["automatic_payment_methods"] = automatic
		if f.since(v2023Aug) {
			p[mayRedirectKey] = automatic["allow_redirects"] != "never"
		}
	}
	if str(p, "confirm") == "true" && amount > 0 && str(p, "currency") != "" && str(p, "payment_method") != "" {
		if _, _, err := f.cardFor(str(p, "payment_method"), "payment_method"); err != nil {
			return nil, err
		}
		if err := f.checkConfirmation(p, automatic != nil && f.since(v2023Aug), p[mayRedirectKey] == true, str(p, "return_url")); err != nil {
			return nil, err
		}
	}
	return f.createIntent(p)
}

func choosesMethods(p map[string]any) bool {
	return p["payment_method_types"] != nil || p["allowed_payment_method_types"] != nil
}

func useChosenMethods(pi object) {
	if pi[mayRedirectKey] == true {
		pi[chosenLaterKey] = true
	}
	delete(pi, mayRedirectKey)
	delete(pi, "automatic_payment_methods")
}

func (f *Fake) requestConfirmation(id string, p map[string]any) (object, *apiError) {
	pi, err := f.get("pi", "payment_intent", id)
	if err == nil && f.openSession(pi) {
		return nil, fail(400, "invalid_request_error", "", "", "You cannot confirm this PaymentIntent because it was created by a Checkout Session. The customer confirms it on the Checkout page.")
	}
	if err == nil && unconfirmed(pi) && (str(p, "payment_method") != "" || pi["payment_method"] != nil) {
		link := str(p, "return_url")
		if link == "" {
			link = str(pi, returnURLKey)
		}
		if pm := str(p, "payment_method"); pm != "" {
			if _, _, err := f.cardFor(pm, "payment_method"); err != nil {
				return nil, err
			}
		}
		_, automatic := pi[mayRedirectKey]
		automatic = automatic && !choosesMethods(p)
		if err := f.checkConfirmation(p, automatic, automatic && pi[mayRedirectKey] == true, link); err != nil {
			return nil, err
		}
		before := copyValue(pi).(object)
		if choosesMethods(p) {
			useChosenMethods(pi)
		}
		unclear := pi[chosenLaterKey] == true && !offSession(p) && link == ""
		out, err := f.confirmIntent(id, p)
		if err != nil && err.status == 400 {
			clear(pi)
			maps.Copy(pi, before)
		} else if unclear {
			f.note("the app confirmed a payment intent without a return_url after choosing its payment methods on an update or on the confirmation; the fake Stripe accepts that, but Stripe's pages don't clearly allow it, so real Stripe may refuse it; sending a return_url is safe")
		}
		return out, err
	}
	return f.confirmIntent(id, p)
}

func (f *Fake) checkConfirmation(p map[string]any, automatic, mayRedirect bool, returnURL string) *apiError {
	if stop, _, err := boolParam(p, "error_on_requires_action"); err != nil {
		return err
	} else if stop && automatic {
		return fail(400, "invalid_request_error", "", "error_on_requires_action",
			"You cannot use `error_on_requires_action` with automatic payment methods. Use it with `payment_method_types` or `allowed_payment_method_types`.")
	}
	if mayRedirect && !offSession(p) && returnURL == "" {
		return fail(400, "invalid_request_error", "", "return_url", returnURLNotice)
	}
	return nil
}

func (f *Fake) releaseHold(charge object, amount int64) {
	if f.since(basil) || amount < 1 {
		return
	}
	refund := object{"id": f.newID("re"), "object": "refund", "amount": amount, "charge": charge["id"],
		"payment_intent": charge["payment_intent"], "currency": charge["currency"], "status": "succeeded",
		"reason": nil, "metadata": object{}, "created": f.now()}
	f.data.Objects[refund["id"].(string)] = refund
	charge["amount_refunded"], charge[releasedKey] = amount, amount
	charge["refunded"] = amount == jsonInt(charge["amount"])
	f.emit("charge.refunded", charge)
	f.emit("charge.refund.updated", refund)
}

func (f *Fake) openSession(pi object) bool {
	s := f.data.Objects[str(pi, sessionKey)]
	return s != nil && s["status"] == "open"
}

func (f *Fake) requestCancellation(id string, p map[string]any) (object, *apiError) {
	if pi, err := f.get("pi", "payment_intent", id); err == nil && f.openSession(pi) {
		return nil, fail(400, "invalid_request_error", "", "", "You cannot cancel this PaymentIntent because it was created by a Checkout Session. Expire the Checkout Session instead.")
	}
	return f.cancelIntent(id, p)
}

func (f *Fake) sessionIntent(s object, customer string) (object, *apiError) {
	if pi := f.data.Objects[str(s, "payment_intent")]; pi != nil {
		pi["amount"], pi["customer"] = s["amount_total"], nullable(customer)
		return pi, nil
	}
	pid := mapParam(s, hidden+"payment_intent_data")
	params := map[string]any{"amount": s["amount_total"], "currency": s["currency"], "customer": customer,
		"metadata": copyValue(metadataOrEmpty(pid)), "description": str(pid, "description")}
	for k := range intentConnectSpec {
		if v, ok := pid[k]; ok {
			params[k] = v
		}
	}
	pi, err := f.createIntent(params)
	if err != nil {
		return nil, err
	}
	for _, k := range []string{"receipt_email", "statement_descriptor"} {
		if v := str(pid, k); v != "" {
			pi[k] = v
		}
	}
	pi[sessionKey] = s["id"]
	return pi, nil
}

func (f *Fake) takeNotes() []string {
	notes := f.versions.notes
	f.versions.notes = nil
	return notes
}

func (f *Fake) note(text string) {
	if !slices.Contains(f.versions.notes, text) {
		f.versions.notes = append(f.versions.notes, text)
	}
}

func (f *Fake) noteFlexibleBilling(sub object) {
	if subscriptionMode(sub) == "flexible" {
		f.note("the app changed a subscription whose billing_mode is flexible, and the fake Stripe billed the change like classic; on real Stripe the amounts, the invoice and the billing date can differ")
	}
}

func (f *Fake) billingMode(p map[string]any, prefix string) (string, *apiError) {
	given := mapParam(p, "billing_mode")
	if flexible, ok := given["flexible"]; ok {
		name := prefix + "[flexible]"
		if str(given, "type") != "flexible" {
			return "", fail(400, "invalid_request_error", "", name, "You can only use `"+name+"` when `"+prefix+"[type]` is `flexible`.")
		}
		options, _ := flexible.(map[string]any)
		if v := str(options, "proration_discounts"); v != "" && v != "included" {
			return "", unsupportedValue(name+"[proration_discounts]", v)
		}
	}
	if given == nil {
		if f.since(clover) {
			return "flexible", nil
		}
		return "classic", nil
	}
	switch mode := str(given, "type"); mode {
	case "classic", "flexible":
		return mode, nil
	case "":
		return "", invalid(prefix+"[type]", "Missing required param: "+prefix+"[type].")
	default:
		return "", fail(400, "invalid_request_error", "parameter_invalid_string", prefix+"[type]", fmt.Sprintf("Invalid %s[type]: must be one of classic or flexible", prefix))
	}
}

func subscriptionMode(sub object) string {
	if mode := str(sub, billingModeKey); mode != "" {
		return mode
	}
	return "classic"
}

func (f *Fake) subscriptionCoupon(p map[string]any) (object, bool, *apiError) {
	id, param := "", "coupon"
	switch {
	case p["coupon"] != nil:
		id = str(p, "coupon")
	case p["discounts"] != nil:
		param = "discounts[0][coupon]"
		list := listParam(p["discounts"])
		if len(list) > 1 {
			return nil, false, fail(400, "invalid_request_error", "", "discounts", "doppel's fake Stripe supports one discount per subscription.")
		}
		if len(list) == 1 {
			d, _ := list[0].(map[string]any)
			for _, k := range []string{"promotion_code", "discount"} {
				if v := str(d, k); v != "" {
					return nil, false, unsupportedValue("discounts[0]["+k+"]", v)
				}
			}
			if id = str(d, "coupon"); id == "" {
				return nil, false, invalid(param, "Missing required param: "+param+".")
			}
		}
	default:
		return nil, false, nil
	}
	if id == "" {
		return nil, true, nil
	}
	c, err := f.ref("coupon", id, param)
	if err != nil {
		return nil, false, err
	}
	if !f.couponValid(c) {
		return nil, false, fail(400, "invalid_request_error", "coupon_expired", param, "This coupon is no longer valid.")
	}
	return c, true, nil
}

func couponCurrency(c object, currency any) *apiError {
	if c != nil && c["currency"] != nil && c["currency"] != currency {
		return fail(400, "invalid_request_error", "", "coupon", "Coupon and subscription must have the same currency.")
	}
	return nil
}

func (f *Fake) fillStatementDescriptor(a object, p map[string]any) {
	if !f.since("2023-10-16") {
		return
	}
	payments := mapParam(mapParam(a, "settings"), "payments")
	if payments == nil || payments["statement_descriptor"] != nil {
		return
	}
	profile, company, person := mapParam(p, "business_profile"), mapParam(p, "company"), mapParam(p, "individual")
	names := []string{str(profile, "name"), str(profile, "url")}
	if a["business_type"] == "individual" {
		names = append(names, strings.TrimSpace(str(person, "first_name")+" "+str(person, "last_name")))
	} else {
		names = append(names, str(company, "name"))
	}
	for _, name := range names {
		if name != "" {
			payments["statement_descriptor"] = descriptorOf(name)
			return
		}
	}
}

func descriptorOf(name string) string {
	name = strings.TrimPrefix(strings.TrimPrefix(name, "https://"), "http://")
	kept := strings.Map(func(r rune) rune {
		if strings.ContainsRune(`<>\'"*`, r) || r > 126 || r < 32 {
			return -1
		}
		return r
	}, name)
	return strings.TrimSpace(strings.ToUpper(kept[:min(len(kept), 22)]))
}
