package stripe

import (
	"fmt"
	"math"
)

func (f *Fake) subscriptionPayer(sub object) string {
	if pm, ok := sub["default_payment_method"].(string); ok && pm != "" {
		return pm
	}
	if is, ok := f.data.Objects[fmt.Sprint(sub["customer"])]["invoice_settings"].(map[string]any); ok {
		pm, _ := is["default_payment_method"].(string)
		return pm
	}
	return ""
}

func (f *Fake) checkPayer(sub object, p map[string]any, due int64) (unpaid bool, err *apiError) {
	if due <= 0 {
		return false, nil
	}
	pm := str(p, "default_payment_method")
	if pm == "" {
		pm = f.subscriptionPayer(sub)
	}
	if pm == "" {
		return false, fail(400, "invalid_request_error", "resource_missing", "",
			"This customer has no attached payment source or default payment method. Please consider adding a default payment method.")
	}
	refusal, err := f.firstPayment(pm, false)
	if err != nil {
		return false, err
	}
	if refusal != nil && str(p, "payment_behavior") == "error_if_incomplete" {
		return false, refusal
	}
	return refusal != nil, nil
}

func (f *Fake) payInvoice(sub, inv object, due int64, unpaid bool) (func(), *apiError) {
	var pi object
	if due > 0 {
		created, err := f.createIntent(map[string]any{"amount": due, "currency": sub["currency"], "customer": sub["customer"],
			"description": "Subscription update"})
		if err != nil {
			return nil, err
		}
		pi = created
		inv["payment_intent"] = pi["id"]
		if unpaid {
			holdInvoice(sub, inv, pi, "past_due")
		}
	}
	pm := f.subscriptionPayer(sub)
	return func() {
		if pi != nil {
			f.confirmIntent(pi["id"].(string), map[string]any{"payment_method": pm})
			if pi["status"] != "succeeded" {
				return
			}
			inv["charge"] = pi["latest_charge"]
		}
		f.emit("invoice.paid", inv)
		f.emit("invoice.payment_succeeded", inv)
	}, nil
}

type prorationLine struct {
	item, price string
	qty, amount int64
	unused      bool
	period      bool
}

func itemAmount(f *Fake, it map[string]any) int64 {
	return jsonInt(f.data.Objects[fmt.Sprint(it["price"])]["unit_amount"]) * jsonInt(it["quantity"])
}

func (f *Fake) prorations(sub object, before, after []any) ([]prorationLine, int64) {
	start, end := jsonInt(sub["current_period_start"]), jsonInt(sub["current_period_end"])
	fraction := 1.0
	if end > start {
		fraction = float64(end-f.now()) / float64(end-start)
	}
	part := func(amount int64) int64 { return int64(math.Round(float64(amount) * fraction)) }
	byID := func(items []any) map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, raw := range items {
			it := raw.(map[string]any)
			out[it["id"].(string)] = it
		}
		return out
	}
	old, next := byID(before), byID(after)
	var lines []prorationLine
	var total int64
	add := func(it map[string]any, unused bool) {
		amount := part(itemAmount(f, it))
		if unused {
			amount = -amount
		}
		lines = append(lines, prorationLine{item: it["id"].(string), price: fmt.Sprint(it["price"]), qty: jsonInt(it["quantity"]),
			amount: amount, unused: unused})
		total += amount
	}
	for _, raw := range before {
		it := raw.(map[string]any)
		n, kept := next[it["id"].(string)]
		if !kept || n["price"] != it["price"] || jsonInt(n["quantity"]) != jsonInt(it["quantity"]) {
			add(it, true)
		}
	}
	for _, raw := range after {
		it := raw.(map[string]any)
		o, existed := old[it["id"].(string)]
		if !existed || o["price"] != it["price"] || jsonInt(o["quantity"]) != jsonInt(it["quantity"]) {
			add(it, false)
		}
	}
	return lines, total
}

func (f *Fake) newProrationInvoice(sub object, lines []prorationLine) (object, int64) {
	id := f.newID("in")
	end := jsonInt(sub["current_period_end"])
	var data []any
	var subtotal int64
	for _, l := range lines {
		name := fmt.Sprint(f.data.Objects[fmt.Sprint(f.data.Objects[l.price]["product"])]["name"])
		desc := fmt.Sprintf("Remaining time on %d × %s after %s", l.qty, name, f.clock().UTC().Format("02 Jan 2006"))
		lineType := "invoiceitem"
		switch {
		case l.unused:
			desc = fmt.Sprintf("Unused time on %d × %s after %s", l.qty, name, f.clock().UTC().Format("02 Jan 2006"))
		case l.period:
			price := f.data.Objects[l.price]
			desc = fmt.Sprintf("%d × %s (at %s / %s)", l.qty, name, money(jsonInt(price["unit_amount"]), fmt.Sprint(price["currency"])),
				price["recurring"].(map[string]any)["interval"])
			lineType = "subscription"
		}
		subtotal += l.amount
		data = append(data, object{
			"id": f.newID("il"), "object": "line_item", "amount": l.amount, "currency": sub["currency"],
			"description": desc, "discountable": true, "discounts": []any{}, "invoice": id, "livemode": false,
			"metadata": object{}, "period": object{"start": f.now(), "end": end}, "price": l.price,
			"proration": !l.period, "quantity": l.qty, "subscription": sub["id"], "subscription_item": l.item, "type": lineType,
		})
	}
	customer := f.data.Objects[sub["customer"].(string)]
	f.data.Counters["_doppel_invoice_number"]++
	inv := object{
		"id": id, "object": "invoice", "account_country": "US", "amount_due": int64(0), "amount_paid": int64(0),
		"amount_remaining": int64(0), "attempt_count": int64(0), "attempted": false,
		"billing_reason": "subscription_update", "collection_method": "charge_automatically", "created": f.now(),
		"currency": sub["currency"], "customer": sub["customer"], "customer_email": customer["email"],
		"customer_name": customer["name"], "default_payment_method": nil, "description": nil, "discounts": []any{},
		"hosted_invoice_url": nil, "invoice_pdf": nil, "livemode": false, "metadata": object{},
		"lines":  object{"object": "list", "data": orEmpty(data), "has_more": false, "url": "/v1/invoices/" + id + "/lines"},
		"number": fmt.Sprintf("DOPPEL-%04d", f.data.Counters["_doppel_invoice_number"]),
		"paid":   true, "payment_intent": nil, "charge": nil, "period_start": f.now(), "period_end": f.now(),
		"status": "paid", "subscription": sub["id"], "subtotal": subtotal, "total": subtotal,
		"starting_balance": int64(0), "ending_balance": nil,
		"status_transitions": object{"finalized_at": f.now(), "paid_at": f.now(), "marked_uncollectible_at": nil, "voided_at": nil},
		"parent": object{"type": "subscription_details", "quote_details": nil,
			"subscription_details": object{"subscription": sub["id"], "metadata": copyValue(sub["metadata"])}},
	}
	if discount := mapParam(sub, "discount"); discount != nil && subtotal > 0 {
		invoiceDiscount(inv, discount, couponAmount(mapParam(discount, "coupon"), subtotal))
	}
	total := jsonInt(inv["total"])
	due := max(total, 0)
	if total < 0 {
		balance := jsonInt(customer["balance"])
		inv["starting_balance"] = balance
		inv["ending_balance"] = balance + total
		customer["balance"] = balance + total
	}
	inv["amount_due"], inv["amount_paid"], inv["attempted"] = due, due, due > 0
	if due > 0 {
		inv["attempt_count"] = int64(1)
	}
	f.data.Objects[id] = inv
	return inv, due
}

type cycle struct {
	interval string
	count    int64
}

func (f *Fake) itemCycle(it map[string]any) cycle {
	rec, _ := f.data.Objects[fmt.Sprint(it["price"])]["recurring"].(map[string]any)
	return cycle{fmt.Sprint(rec["interval"]), jsonInt(rec["interval_count"])}
}

func (f *Fake) cycleChange(current, next []any) (cycle, bool, *apiError) {
	c := f.itemCycle(next[0].(map[string]any))
	for _, raw := range next[1:] {
		if f.itemCycle(raw.(map[string]any)) != c {
			return c, false, fail(400, "invalid_request_error", "", "items",
				"All prices on a subscription must have the same `currency` and `recurring.interval`.")
		}
	}
	return c, c != f.itemCycle(current[0].(map[string]any)), nil
}

func (f *Fake) cycleLines(sub object, current, next []any, prorate bool) ([]prorationLine, int64) {
	var lines []prorationLine
	var total int64
	if prorate {
		credits, _ := f.prorations(sub, current, nil)
		for _, l := range credits {
			lines = append(lines, l)
			total += l.amount
		}
	}
	for _, raw := range next {
		it := raw.(map[string]any)
		amount := itemAmount(f, it)
		lines = append(lines, prorationLine{item: it["id"].(string), price: fmt.Sprint(it["price"]), qty: jsonInt(it["quantity"]),
			amount: amount, period: true})
		total += amount
	}
	return lines, total
}

func (f *Fake) checkTrialEnd(sub object, p map[string]any) (func() (func(), *apiError), *apiError) {
	v, ok := p["trial_end"]
	if !ok {
		return nil, nil
	}
	if sub["status"] != "trialing" {
		return nil, unsupportedValue("trial_end", fmt.Sprint(v))
	}
	interval, count := f.subscriptionInterval(sub)
	if v == "now" {
		amount := f.subscriptionAmount(sub)
		due := amount - couponAmount(mapParam(mapParam(sub, "discount"), "coupon"), amount)
		unpaid, err := f.checkPayer(sub, p, due)
		if err != nil {
			return nil, err
		}
		return func() (func(), *apiError) {
			start := f.clock().UTC()
			end := addInterval(start, interval, count)
			f.setPeriod(sub, start.Unix(), end.Unix())
			sub["status"], sub["trial_end"], sub["billing_cycle_anchor"] = "active", start.Unix(), start.Unix()
			inv := f.newInvoice(sub, due, start.Unix(), end.Unix())
			inv["billing_reason"] = "subscription_update"
			sub["latest_invoice"] = inv["id"]
			return f.payInvoice(sub, inv, due, unpaid)
		}, nil
	}
	at, isInt := integer(v)
	if !isInt {
		return nil, fail(400, "invalid_request_error", "parameter_invalid_integer", "trial_end",
			fmt.Sprintf("Invalid timestamp: must be an integer Unix timestamp in the future, or \"now\" (got %v)", v))
	}
	if at <= f.now() {
		return nil, fail(400, "invalid_request_error", "", "trial_end", "Invalid timestamp: must be an integer Unix timestamp in the future.")
	}
	return func() (func(), *apiError) {
		f.setPeriod(sub, jsonInt(sub["current_period_start"]), at)
		sub["trial_end"], sub["billing_cycle_anchor"] = at, at
		return nil, nil
	}, nil
}

func (f *Fake) subscriptionInterval(sub object) (string, int64) {
	first := sub["items"].(map[string]any)["data"].([]any)[0].(map[string]any)
	rec, _ := f.data.Objects[fmt.Sprint(first["price"])]["recurring"].(map[string]any)
	return fmt.Sprint(rec["interval"]), jsonInt(rec["interval_count"])
}

func (f *Fake) subscriptionAmount(sub object) int64 {
	var amount int64
	for _, raw := range sub["items"].(map[string]any)["data"].([]any) {
		amount += itemAmount(f, raw.(map[string]any))
	}
	return amount
}

func (f *Fake) setPeriod(sub object, start, end int64) {
	sub["current_period_start"], sub["current_period_end"] = start, end
	for _, raw := range sub["items"].(map[string]any)["data"].([]any) {
		it := raw.(map[string]any)
		it["current_period_start"], it["current_period_end"] = start, end
	}
	if sub["cancel_at_period_end"] == true {
		sub["cancel_at"] = end
	}
}

func (f *Fake) checkSubscriptionCoupon(sub object, p map[string]any) (func(), *apiError) {
	v, ok := p["coupon"]
	if !ok {
		return nil, nil
	}
	id, _ := v.(string)
	if id == "" {
		return func() { sub["discount"], sub["discounts"] = nil, []any{} }, nil
	}
	c, err := f.ref("coupon", id, "coupon")
	if err != nil {
		return nil, err
	}
	if !f.couponValid(c) {
		return nil, fail(400, "invalid_request_error", "coupon_expired", "coupon", "This coupon is no longer valid.")
	}
	if c["currency"] != nil && c["currency"] != sub["currency"] {
		return nil, fail(400, "invalid_request_error", "", "coupon", "Coupon and subscription must have the same currency.")
	}
	return func() {
		d := f.newDiscount(c, fmt.Sprint(sub["customer"]), sub["id"].(string))
		sub["discount"], sub["discounts"] = d, []any{d["id"]}
	}, nil
}
