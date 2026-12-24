package paddle

import (
	"fmt"
	"net/url"
	"time"
)

func addPeriod(t time.Time, cycle any) time.Time {
	c := obj(cycle)
	n, _ := intOf(c["frequency"])
	k := int(n)
	switch c["interval"] {
	case "day":
		return t.AddDate(0, 0, k)
	case "week":
		return t.AddDate(0, 0, 7*k)
	case "month":
		return t.AddDate(0, k, 0)
	case "year":
		return t.AddDate(k, 0, 0)
	}
	return t
}

func (f *Fake) newSubscription(t object) object {
	var cycle, trial any
	for _, it := range list(t["items"]) {
		price := obj(obj(it)["price"])
		if price["billing_cycle"] != nil {
			cycle = price["billing_cycle"]
			if price["trial_period"] != nil && trial == nil {
				trial = price["trial_period"]
			}
		}
	}
	status, end := "active", addPeriod(f.clock(), cycle)
	var firstBilled any = f.now()
	if trial != nil {
		status, end, firstBilled = "trialing", addPeriod(f.clock(), trial), nil
	}
	id := f.newID("sub")
	var items []any
	for _, it := range list(t["items"]) {
		item := obj(it)
		price := obj(item["price"])
		if price["billing_cycle"] == nil {
			continue
		}
		si := f.subscriptionItem(price, item["quantity"], status, end)
		if trial != nil {
			si["previously_billed_at"] = nil
			si["trial_dates"] = object{"starts_at": f.now(), "ends_at": stamp(end)}
		}
		items = append(items, si)
	}
	s := object{"id": id, "status": status, "customer_id": t["customer_id"], "address_id": t["address_id"],
		"business_id": t["business_id"], "currency_code": t["currency_code"], "created_at": f.now(), "updated_at": f.now(),
		"started_at": f.now(), "first_billed_at": firstBilled, "next_billed_at": stamp(end), "paused_at": nil, "canceled_at": nil,
		"discount": nil, "collection_mode": "automatic", "billing_details": nil,
		"current_billing_period": object{"starts_at": f.now(), "ends_at": stamp(end)},
		"billing_cycle":          copyValue(cycle), "scheduled_change": nil, "items": items, "custom_data": copyValue(t["custom_data"]),
		"management_urls": object{"update_payment_method": f.baseURL() + "/subscriptions/" + id + "/update-payment-method",
			"cancel": f.baseURL() + "/subscriptions/" + id + "/cancel"},
		"import_meta": nil}
	f.data.Objects[id] = s
	return s
}

func (f *Fake) subscriptionItem(price object, quantity any, status string, end time.Time) object {
	if status != "trialing" {
		status = "active"
	}
	return object{"status": status, "quantity": quantity, "recurring": true, "created_at": f.now(), "updated_at": f.now(),
		"previously_billed_at": f.now(), "next_billed_at": stamp(end), "trial_dates": nil,
		"price": copyValue(price), "product": visible(f.data.Objects[str(price, "product_id")])}
}

func (f *Fake) renderSubscription(s object, inc map[string]bool) object {
	out := visible(s)
	if inc["next_transaction"] {
		out["next_transaction"] = nil
		if s["status"] == "active" || s["status"] == "trialing" {
			start, _ := time.Parse(time.RFC3339Nano, str(s, "next_billed_at"))
			t := f.subscriptionTransaction(s, nil)
			t["items"] = append(list(t["items"]), list(s[hidden+"pending"])...)
			d := f.details(t)
			out["next_transaction"] = object{"billing_period": object{"starts_at": s["next_billed_at"], "ends_at": stamp(addPeriod(start, s["billing_cycle"]))},
				"details": object{"tax_rates_used": d["tax_rates_used"], "totals": d["totals"], "line_items": d["line_items"]}, "adjustments": []any{}}
		}
	}
	if inc["recurring_transaction_details"] {
		d := f.details(f.subscriptionTransaction(s, nil))
		out["recurring_transaction_details"] = object{"tax_rates_used": d["tax_rates_used"], "totals": d["totals"], "line_items": d["line_items"]}
	}
	return out
}

func (f *Fake) subscriptionTransaction(s object, items []any) object {
	if items == nil {
		for _, it := range list(s["items"]) {
			si := obj(it)
			items = append(items, object{"price_id": obj(si["price"])["id"], "price": copyValue(si["price"]), "quantity": si["quantity"],
				"proration": nil, hidden + "trial": false})
		}
	}
	return object{"status": "draft", "currency_code": s["currency_code"], "items": items}
}

func (f *Fake) bill(s object, items []any, origin string, credit int64) object {
	f.lines(items)
	t := object{"id": f.newID("txn"), "status": "ready", "customer_id": s["customer_id"], "address_id": s["address_id"],
		"business_id": s["business_id"], "custom_data": nil, "currency_code": s["currency_code"], "origin": origin,
		"subscription_id": s["id"], "invoice_id": nil, "invoice_number": nil, "collection_mode": "automatic", "discount_id": nil,
		"billing_details": nil, "billing_period": copyValue(s["current_billing_period"]), "items": items, "payments": []any{},
		"created_at": f.now(), "updated_at": f.now(), "billed_at": nil, "revised_at": nil}
	if credit > 0 {
		t[hidden+"credit"] = itoa(credit)
	}
	f.data.Objects[t["id"].(string)] = t
	f.emit("transaction.created", f.renderTransaction(t, nil))
	grand := amountOf(obj(f.details(t)["totals"])["grand_total"])
	t["payments"] = []any{object{"payment_attempt_id": f.uuid("payment"), "stored_payment_method_id": f.uuid("stored"),
		"payment_method_id": f.newID("paymtd"), "amount": itoa(grand), "status": "captured", "error_code": nil,
		"method_details": object{"type": "card", "card": object{"type": "visa", "last4": "4242", "expiry_month": 1, "expiry_year": 2030, "cardholder_name": nil}},
		"created_at":     f.now(), "captured_at": f.now()}}
	f.pay(t)
	f.complete(t)
	return t
}

var subscriptionFilters = map[string]bool{"id": true, "customer_id": true, "status": true, "price_id": true, "address_id": true,
	"collection_mode": true, "scheduled_change_action": true}

func (f *Fake) subscriptions(q request) result {
	p := q.parts
	m := q.method
	if len(p) == 1 && m == "GET" {
		keep := func(o object, query url.Values) (bool, *apiError) {
			price := query.Get("price_id") == ""
			for _, it := range list(o["items"]) {
				price = price || inList(query, "price_id", str(obj(obj(it)["price"]), "id"))
			}
			action := ""
			if sc := obj(o["scheduled_change"]); sc != nil {
				action = str(sc, "action")
			}
			return price && inList(query, "id", str(o, "id")) && inList(query, "customer_id", str(o, "customer_id")) &&
				inList(query, "status", str(o, "status")) && inList(query, "address_id", str(o, "address_id")) &&
				inList(query, "collection_mode", str(o, "collection_mode")) && inList(query, "scheduled_change_action", action), nil
		}
		return f.page(q, f.ofKind("sub"), subscriptionFilters, keep, func(o object) object { return f.renderSubscription(o, nil) })
	}
	if len(p) < 2 {
		return failed(routeMissing(m, q.path))
	}
	s, err := f.get("sub", p[1])
	if err != nil {
		return failed(err)
	}
	inc, err := includes(q.query, "next_transaction", "recurring_transaction_details")
	if err != nil {
		return failed(err)
	}
	action := ""
	if len(p) == 3 {
		action = p[2]
	}
	if len(p) > 3 || (len(p) == 2 && m != "GET" && m != "PATCH") || (len(p) == 3 && m != "POST") {
		return failed(routeMissing(m, q.path))
	}
	if m == "GET" {
		return ok(f.renderSubscription(s, inc))
	}
	if s["status"] == "canceled" {
		return failed(requestError(400, "subscription_update_when_canceled", "subscription "+p[1]+" is canceled and can't be changed"))
	}
	var e *apiError
	switch action {
	case "":
		e = f.updateSubscription(s, q.body)
	case "pause":
		e = f.pauseSubscription(s, q.body)
	case "resume":
		e = f.resumeSubscription(s, q.body)
	case "cancel":
		e = f.cancelSubscription(s, q.body)
	case "activate":
		e = f.activateSubscription(s, q.body)
	case "charge":
		e = f.chargeSubscription(s, q.body)
	default:
		return failed(routeMissing(m, q.path))
	}
	if e != nil {
		return failed(e)
	}
	return ok(f.renderSubscription(s, inc))
}

var updateSubscriptionSpec = spec{"items": []spec{{"price_id": nil, "quantity": nil, "price": free}}, "proration_billing_mode": nil,
	"custom_data": free, "scheduled_change": free, "address_id": nil, "business_id": nil, "customer_id": nil, "currency_code": nil,
	"next_billed_at": nil, "discount": free, "collection_mode": nil, "billing_details": free, "on_payment_failure": nil}

var prorationModes = []string{"prorated_immediately", "prorated_next_billing_period", "full_immediately", "full_next_billing_period", "do_not_bill"}

func subscriptionError(code, detail string) *apiError {
	e := requestError(400, code, detail)
	e.docs = "https://developer.paddle.com/errors/subscriptions/" + code
	return e
}

func keepQuantities(s object, raw []any) ([]any, *apiError) {
	current := map[string]int64{}
	for _, it := range list(s["items"]) {
		n, _ := intOf(obj(it)["quantity"])
		current[str(obj(obj(it)["price"]), "id")] += n
	}
	seen := map[string]bool{}
	out := make([]any, len(raw))
	for i, it := range raw {
		item := copyValue(obj(it)).(object)
		out[i] = item
		id := str(item, "price_id")
		if id == "" {
			continue
		}
		if seen[id] {
			return nil, subscriptionError("subscription_duplicate_price_ids", "A subscription can't have multiple items with the same `price_id`.")
		}
		seen[id] = true
		if item["quantity"] != nil {
			continue
		}
		n, exists := current[id]
		if !exists {
			return nil, subscriptionError("subscription_quantity_missing_for_new_items", "the quantity field must be included for each new item to be added")
		}
		item["quantity"], item[hidden+"kept"] = n, true
	}
	return out, nil
}

func (f *Fake) updateSubscription(s object, body any) *apiError {
	if err := check(body, updateSubscriptionSpec); err != nil {
		return err
	}
	b := obj(body)
	for _, k := range []string{"customer_id", "currency_code", "next_billed_at", "discount", "billing_details"} {
		if v, present := b[k]; present && v != nil {
			return unsupported(k, "changing a subscription's "+k)
		}
	}
	if err := oneOf(b, "collection_mode", "automatic"); err != nil {
		return unsupported("collection_mode", "collection_mode manual (invoicing)")
	}
	if err := oneOf(b, "proration_billing_mode", prorationModes...); err != nil {
		return err
	}
	if err := oneOf(b, "on_payment_failure", "prevent_change", "apply_change"); err != nil {
		return err
	}
	if v, present := b["scheduled_change"]; present && v != nil {
		return unsupported("scheduled_change", "setting a scheduled change (only null, which removes it)")
	}
	if v, present := b["custom_data"]; present && v != nil && obj(v) == nil {
		return invalidField("custom_data", "must be an object or null")
	}
	next := copyValue(s).(object)
	if err := f.parties(next, object{"address_id": b["address_id"], "business_id": b["business_id"]}); err != nil && (b["address_id"] != nil || b["business_id"] != nil) {
		return err
	}
	for _, k := range []string{"address_id", "business_id"} {
		if b[k] == nil {
			next[k] = s[k]
		}
	}
	var bill []any
	var credit int64
	mode := str(b, "proration_billing_mode")
	if b["items"] != nil {
		if mode == "" {
			return invalidField("proration_billing_mode", "is required when items change")
		}
		raw, err := keepQuantities(s, list(b["items"]))
		if err != nil {
			return err
		}
		items, _, err := f.items(raw, str(s, "currency_code"), "items")
		if err != nil {
			return err
		}
		end, _ := time.Parse(time.RFC3339Nano, str(s, "next_billed_at"))
		old := map[string]object{}
		for _, it := range list(s["items"]) {
			old[str(obj(obj(it)["price"]), "id")] = obj(it)
		}
		var newItems []any
		for i, it := range items {
			item := obj(it)
			price := obj(item["price"])
			if price["billing_cycle"] == nil {
				return invalidField(fmt.Sprintf("items[%d].price_id", i), "must be a recurring price; charge one-time prices with POST /subscriptions/{id}/charge")
			}
			if !sameCycle(price["billing_cycle"], s["billing_cycle"]) {
				return unsupported(fmt.Sprintf("items[%d].price_id", i), "changing a subscription's billing cycle")
			}
			si := f.subscriptionItem(price, item["quantity"], str(s, "status"), end)
			if o := old[str(price, "id")]; o != nil {
				si["created_at"], si["previously_billed_at"], si["trial_dates"] = o["created_at"], o["previously_billed_at"], o["trial_dates"]
			}
			newItems = append(newItems, si)
		}
		if s["status"] == "active" && (mode == "prorated_immediately" || mode == "full_immediately") {
			for _, it := range items {
				item := obj(it)
				item[hidden+"trial"] = false
				item["proration"] = object{"rate": "1", "billing_period": copyValue(s["current_billing_period"])}
				bill = append(bill, item)
			}
			if mode == "prorated_immediately" {
				credit = amountOf(obj(f.details(f.subscriptionTransaction(s, nil))["totals"])["total"])
			}
		}
		next["items"] = newItems
	}
	if v, present := b["custom_data"]; present {
		next["custom_data"] = copyValue(v)
	}
	if _, present := b["scheduled_change"]; present {
		next["scheduled_change"] = nil
	}
	next["updated_at"] = f.now()
	for k, v := range next {
		s[k] = v
	}
	f.emit("subscription.updated", f.renderSubscription(s, nil))
	if bill != nil {
		f.bill(s, bill, "subscription_update", credit)
	}
	return nil
}

func (f *Fake) pauseSubscription(s object, body any) *apiError {
	if err := check(body, spec{"effective_from": nil, "resume_at": nil, "on_resume": nil}); err != nil {
		return err
	}
	b := obj(body)
	if err := oneOf(b, "effective_from", "next_billing_period", "immediately"); err != nil {
		return err
	}
	if err := oneOf(b, "on_resume", "start_new_billing_period", "continue_existing_billing_period"); err != nil {
		return err
	}
	if s["status"] != "active" {
		return requestError(400, "subscription_not_active", "doppel's fake Paddle pauses only an active subscription; "+s["id"].(string)+" is "+s["status"].(string))
	}
	var resumeAt any
	if v := str(b, "resume_at"); v != "" {
		if _, err := time.Parse(time.RFC3339Nano, v); err != nil {
			return invalidField("resume_at", "must be an RFC 3339 datetime")
		}
		resumeAt = v
	}
	if str(b, "effective_from") == "immediately" {
		s["status"], s["paused_at"], s["next_billed_at"], s["current_billing_period"] = "paused", f.now(), nil, nil
		s["scheduled_change"] = nil
		if resumeAt != nil {
			s["scheduled_change"] = object{"action": "resume", "effective_at": resumeAt, "resume_at": nil}
		}
		for _, it := range list(s["items"]) {
			obj(it)["next_billed_at"] = nil
		}
		s["updated_at"] = f.now()
		f.emit("subscription.paused", f.renderSubscription(s, nil))
		return nil
	}
	s["scheduled_change"] = object{"action": "pause", "effective_at": s["next_billed_at"], "resume_at": resumeAt}
	s["updated_at"] = f.now()
	f.emit("subscription.updated", f.renderSubscription(s, nil))
	return nil
}

func (f *Fake) resumeSubscription(s object, body any) *apiError {
	if err := check(body, spec{"effective_from": nil, "on_resume": nil}); err != nil {
		return err
	}
	b := obj(body)
	if err := oneOf(b, "on_resume", "start_new_billing_period", "continue_existing_billing_period"); err != nil {
		return err
	}
	if b["on_resume"] == "continue_existing_billing_period" {
		return unsupported("on_resume", "on_resume continue_existing_billing_period")
	}
	if s["status"] != "paused" {
		return requestError(400, "subscription_not_paused", "doppel's fake Paddle resumes only a paused subscription; "+s["id"].(string)+" is "+s["status"].(string))
	}
	from := str(b, "effective_from")
	if from != "" && from != "immediately" {
		if _, err := time.Parse(time.RFC3339Nano, from); err != nil {
			return invalidField("effective_from", "must be immediately or an RFC 3339 datetime")
		}
		s["scheduled_change"] = object{"action": "resume", "effective_at": from, "resume_at": nil}
		s["updated_at"] = f.now()
		f.emit("subscription.updated", f.renderSubscription(s, nil))
		return nil
	}
	f.startPeriod(s)
	s["status"], s["paused_at"], s["scheduled_change"] = "active", nil, nil
	f.emit("subscription.resumed", f.renderSubscription(s, nil))
	f.bill(s, f.subscriptionTransaction(s, nil)["items"].([]any), "subscription_recurring", 0)
	return nil
}

func (f *Fake) startPeriod(s object) {
	end := addPeriod(f.clock(), s["billing_cycle"])
	s["current_billing_period"] = object{"starts_at": f.now(), "ends_at": stamp(end)}
	s["next_billed_at"] = stamp(end)
	s["updated_at"] = f.now()
	for _, it := range list(s["items"]) {
		item := obj(it)
		item["status"], item["previously_billed_at"], item["next_billed_at"], item["updated_at"] = "active", f.now(), stamp(end), f.now()
	}
}

func (f *Fake) cancelSubscription(s object, body any) *apiError {
	if err := check(body, spec{"effective_from": nil}); err != nil {
		return err
	}
	b := obj(body)
	if err := oneOf(b, "effective_from", "next_billing_period", "immediately"); err != nil {
		return err
	}
	if str(b, "effective_from") == "immediately" || s["status"] == "paused" {
		s["status"], s["canceled_at"], s["next_billed_at"], s["current_billing_period"], s["scheduled_change"] = "canceled", f.now(), nil, nil, nil
		for _, it := range list(s["items"]) {
			obj(it)["status"], obj(it)["next_billed_at"] = "inactive", nil
		}
		s["updated_at"] = f.now()
		f.emit("subscription.canceled", f.renderSubscription(s, nil))
		return nil
	}
	s["scheduled_change"] = object{"action": "cancel", "effective_at": s["next_billed_at"], "resume_at": nil}
	s["updated_at"] = f.now()
	f.emit("subscription.updated", f.renderSubscription(s, nil))
	return nil
}

func (f *Fake) activateSubscription(s object, body any) *apiError {
	if err := check(body, spec{}); err != nil {
		return err
	}
	if s["status"] != "trialing" {
		return requestError(400, "subscription_not_trialing", "doppel's fake Paddle activates only a trialing subscription; "+s["id"].(string)+" is "+s["status"].(string))
	}
	f.startPeriod(s)
	s["status"], s["first_billed_at"] = "active", f.now()
	for _, it := range list(s["items"]) {
		obj(it)["trial_dates"] = nil
	}
	f.emit("subscription.activated", f.renderSubscription(s, nil))
	f.bill(s, f.subscriptionTransaction(s, nil)["items"].([]any), "subscription_recurring", 0)
	return nil
}

func (f *Fake) chargeSubscription(s object, body any) *apiError {
	if err := check(body, spec{"effective_from": nil, "items": []spec{{"price_id": nil, "quantity": nil, "price": free}}, "on_payment_failure": nil}); err != nil {
		return err
	}
	b := obj(body)
	if b["effective_from"] == nil {
		return invalidField("effective_from", "is required")
	}
	if err := oneOf(b, "effective_from", "next_billing_period", "immediately"); err != nil {
		return err
	}
	if err := oneOf(b, "on_payment_failure", "prevent_change", "apply_change"); err != nil {
		return err
	}
	if s["status"] != "active" {
		return requestError(400, "subscription_not_active", "doppel's fake Paddle charges only an active subscription; "+s["id"].(string)+" is "+s["status"].(string))
	}
	items, _, err := f.items(list(b["items"]), str(s, "currency_code"), "items")
	if err != nil {
		return err
	}
	for i, it := range items {
		if obj(obj(it)["price"])["billing_cycle"] != nil {
			return invalidField(fmt.Sprintf("items[%d].price_id", i), "must be a one-time price, not a recurring one")
		}
		obj(it)[hidden+"trial"] = false
	}
	if b["effective_from"] == "immediately" {
		f.bill(s, items, "subscription_charge", 0)
		return nil
	}
	s[hidden+"pending"] = append(list(s[hidden+"pending"]), items...)
	s["updated_at"] = f.now()
	f.emit("subscription.updated", f.renderSubscription(s, nil))
	return nil
}
