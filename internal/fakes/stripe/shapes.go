package stripe

import (
	"fmt"
	"strings"
)

const (
	v2022Aug    = "2022-08-01"
	v2022Nov    = "2022-11-15"
	v2023Aug    = "2023-08-16"
	v2024Apr    = "2024-04-10"
	basil       = "2025-03-31.basil"
	basilJune   = "2025-06-30.basil"
	basilJuly   = "2025-07-30.basil"
	clover      = "2025-09-30.clover"
	cloverJan   = "2026-01-28.clover"
	dahlia      = "2026-03-25.dahlia"
	dahliaMay   = "2026-05-27.dahlia"
	endiveOct   = "2026-10-28.endive"
	planShape   = "plan"
	periodStart = "current_period_start"
	periodEnd   = "current_period_end"
)

var newestShapes map[string]func(f *Fake, out, stored object)

func init() {
	newestShapes = map[string]func(f *Fake, out, stored object){
		"subscription": func(_ *Fake, out, stored object) {
			remove(out, periodStart, periodEnd, "discount")
			out["billing_mode"] = object{"type": subscriptionMode(stored), "flexible": nil}
			if subscriptionMode(stored) == "flexible" {
				out["billing_mode"].(object)["flexible"] = object{"proration_discounts": "included"}
			}
			out["invoice_settings"] = object{"account_tax_ids": nil, "custom_fields": nil, "description": nil, "footer": nil, "issuer": object{"type": "self"}}
			out["billing_schedules"] = []any{}
		},
		"invoice": func(_ *Fake, out, _ object) {
			remove(out, "payment_intent", "charge", "paid", "paid_out_of_band", "subscription", "discount")
			for _, k := range []string{"amount_shipping", "amount_overpaid", "amount_paid_off_stripe"} {
				out[k] = int64(0)
			}
			out["issuer"], out["total_taxes"], out["rendering"] = object{"type": "self"}, []any{}, nil
		},
		"line_item": newestLine,
		"discount": func(_ *Fake, out, _ object) {
			coupon, _ := out["coupon"].(object)
			remove(out, "coupon")
			out["source"] = object{"type": "coupon", "coupon": coupon["id"]}
		},
		"price": func(_ *Fake, out, _ object) {
			if recurring, ok := out["recurring"].(object); ok {
				remove(recurring, "aggregate_usage")
			}
		},
		planShape: func(_ *Fake, out, _ object) { remove(out, "aggregate_usage") },
		"checkout.session": func(_ *Fake, out, _ object) {
			remove(out, "shipping", "shipping_details")
			if out["ui_mode"] == "hosted" {
				out["ui_mode"] = "hosted_page"
			}
		},
		"billing_portal.configuration": func(_ *Fake, out, _ object) {
			features, _ := out["features"].(object)
			if features == nil {
				return
			}
			features["subscription_pause"] = object{"enabled": false, "duration": object{"type": "indefinite", "interval_options": []any{}}}
			update, _ := features["subscription_update"].(object)
			if update == nil {
				return
			}
			update["trial_update_behavior"] = "end_trial"
			for _, p := range listParam(update["products"]) {
				if product, ok := p.(object); ok {
					product["adjustable_quantity"] = object{"enabled": false, "maximum": nil, "minimum": int64(1)}
				}
			}
		},
	}
	changes = []change{
		{v2022Aug, "checkout.session", func(_ *Fake, out, stored object) {
			remove(out, "shipping_details", "shipping_cost")
			out["shipping"] = copyValue(stored["shipping"])
		}},
		{v2022Aug, "customer", func(_ *Fake, out, _ object) { out["default_currency"] = out["currency"] }},
		{v2022Nov, "payment_intent", func(f *Fake, out, stored object) {
			out["charges"] = f.chargesOf(str(stored, "id"))
		}},
		{v2022Nov, "charge", func(f *Fake, out, stored object) { out["refunds"] = f.refundsOf(str(stored, "id")) }},
		{v2022Nov, "invoice", func(_ *Fake, out, _ object) { remove(out, "amount_shipping", "subscription_details") }},
		{v2023Aug, "product", func(_ *Fake, out, _ object) { remove(out, "features") }},
		{v2024Apr, "product", func(_ *Fake, out, _ object) {
			out["features"] = out["marketing_features"]
			remove(out, "marketing_features")
		}},
		{v2024Apr, "invoice", func(_ *Fake, out, _ object) {
			remove(out, "issuer", "rendering")
			out["rendering_options"] = nil
		}},
		{v2024Apr, "subscription", func(_ *Fake, out, _ object) { remove(out, "invoice_settings") }},
		{v2024Apr, "billing_portal.configuration", func(_ *Fake, out, _ object) {
			if features, ok := out["features"].(object); ok {
				features["subscription_pause"] = object{"enabled": false}
			}
		}},
		{basil, "subscription", func(f *Fake, out, stored object) {
			out[periodStart], out[periodEnd] = stored[periodStart], stored[periodEnd]
			out["discount"] = f.shown(stored["discount"])
		}},
		{basil, "subscription_item", func(_ *Fake, out, _ object) { remove(out, periodStart, periodEnd) }},
		{basil, "invoice", oldInvoice},
		{basil, "line_item", oldLine},
		{basil, "payment_intent", func(f *Fake, out, stored object) { out["invoice"] = f.invoiceOf("payment_intent", stored) }},
		{basil, "charge", func(f *Fake, out, stored object) {
			out["invoice"] = f.invoiceOf("charge", stored)
			if stored[releasedKey] != nil && stored["captured"] == false {
				out["amount_captured"] = nil
			}
		}},
		{basil, "price", func(_ *Fake, out, _ object) {
			if recurring, ok := out["recurring"].(object); ok {
				recurring["aggregate_usage"] = nil
			}
		}},
		{basil, planShape, func(_ *Fake, out, _ object) { out["aggregate_usage"] = nil }},
		{basil, "checkout.session", func(_ *Fake, out, stored object) {
			remove(out, "collected_information")
			out["shipping_details"] = copyValue(stored["shipping_details"])
		}},
		{basilJune, "subscription", func(_ *Fake, out, _ object) { remove(out, "billing_mode") }},
		{basilJuly, "billing_portal.configuration", func(_ *Fake, out, _ object) {
			for _, p := range listParam(mapParam(mapParam(out, "features"), "subscription_update")["products"]) {
				if product, ok := p.(object); ok {
					remove(product, "adjustable_quantity")
				}
			}
		}},
		{clover, "billing_portal.configuration", func(_ *Fake, out, _ object) {
			remove(mapParam(mapParam(out, "features"), "subscription_update"), "trial_update_behavior")
		}},
		{clover, "subscription", func(_ *Fake, out, _ object) { remove(mapParam(out, "billing_mode"), "flexible") }},
		{clover, "discount", func(f *Fake, out, stored object) {
			remove(out, "source")
			out["coupon"] = f.shown(stored["coupon"])
		}},
		{cloverJan, "line_item", func(_ *Fake, out, _ object) { remove(out, "subtotal") }},
		{dahlia, "checkout.session", func(_ *Fake, out, _ object) {
			if out["ui_mode"] == "hosted_page" {
				out["ui_mode"] = "hosted"
			}
		}},
		{dahliaMay, "invoice", func(_ *Fake, out, _ object) { remove(out, "amount_paid_off_stripe") }},
		{dahliaMay, "subscription", func(_ *Fake, out, _ object) { remove(out, "billing_schedules") }},
		{"2026-06-24.dahlia", "subscription", func(_ *Fake, out, _ object) {
			remove(mapParam(out, "invoice_settings"), "custom_fields", "description", "footer")
		}},
		{endiveOct, "billing_portal.configuration", func(_ *Fake, out, _ object) { remove(mapParam(out, "features"), "subscription_pause") }},
	}
}

func remove(m object, keys ...string) {
	for _, k := range keys {
		delete(m, k)
	}
}

func (f *Fake) shown(v any) any {
	if obj, ok := v.(object); ok {
		return f.render(obj)
	}
	return v
}

func newestLine(f *Fake, out, stored object) {
	price, _ := stored["price"].(string)
	proration := stored["proration"] == true
	details := object{"proration": proration, "proration_details": object{"credited_items": nil}, "subscription": stored["subscription"]}
	parent := object{"type": "subscription_item_details", "subscription_item_details": details, "invoice_item_details": nil}
	if stored["type"] == "invoiceitem" {
		parent = object{"type": "invoice_item_details", "invoice_item_details": details, "subscription_item_details": nil}
		details["invoice_item"] = invoiceItemOf(stored)
	} else {
		details["invoice_item"], details["subscription_item"] = nil, stored["subscription_item"]
	}
	remove(out, "price", "plan", "type", "proration", "subscription_item")
	out["parent"], out["taxes"], out["subtotal"] = parent, []any{}, stored["amount"]
	out["pricing"] = object{"type": "price_details", "unit_amount_decimal": f.data.Objects[price]["unit_amount_decimal"],
		"price_details": object{"price": price, "product": f.data.Objects[price]["product"]}}
}

func invoiceItemOf(line object) string {
	return "ii_" + strings.TrimPrefix(str(line, "id"), "il_")
}

func oldLine(f *Fake, out, stored object) {
	remove(out, "parent", "pricing", "taxes")
	for _, k := range []string{"type", "proration"} {
		out[k] = stored[k]
	}
	if stored["type"] == "invoiceitem" {
		out["invoice_item"] = invoiceItemOf(stored)
	}
	if item := stored["subscription_item"]; item != nil {
		out["subscription_item"] = item
	}
	out["proration_details"] = object{"credited_items": nil}
	out["tax_amounts"], out["tax_rates"] = []any{}, []any{}
	out["price"], out["plan"] = nil, nil
	if price := f.data.Objects[fmt.Sprint(stored["price"])]; price != nil {
		out["price"], out["plan"] = f.render(price), f.planOf(price)
	}
}

func oldInvoice(f *Fake, out, stored object) {
	remove(out, "parent", "amount_overpaid", "total_taxes")
	for _, k := range []string{"payment_intent", "charge", "paid", "subscription"} {
		out[k] = stored[k]
	}
	out["paid_out_of_band"], out["discount"] = false, f.shown(stored["discount"])
	out["subscription_details"] = nil
	if details := mapParam(mapParam(stored, "parent"), "subscription_details"); details != nil {
		out["subscription_details"] = object{"metadata": copyValue(details["metadata"])}
	}
	out["tax"], out["total_tax_amounts"], out["application_fee_amount"], out["transfer_data"] = nil, []any{}, nil, nil
}

type readIndex struct {
	groups map[[3]string]map[string][]object
}

func (f *Fake) onlyReading() func() {
	if f.index != nil {
		return func() {}
	}
	f.index = &readIndex{groups: map[[3]string]map[string][]object{}}
	return func() { f.index = nil }
}

func (f *Fake) byField(prefix, kind, field string) map[string][]object {
	key := [3]string{prefix, kind, field}
	if f.index != nil && f.index.groups[key] != nil {
		return f.index.groups[key]
	}
	groups := map[string][]object{}
	for _, o := range f.allOfKind(prefix, kind) {
		if id := str(o, field); id != "" {
			groups[id] = append(groups[id], o)
		}
	}
	if f.index != nil {
		f.index.groups[key] = groups
	}
	return groups
}

func (f *Fake) invoiceOf(field string, paid object) any {
	if invoices := f.byField("in", "invoice", field)[str(paid, "id")]; len(invoices) > 0 {
		return invoices[0]["id"]
	}
	return nil
}

const couponDeleted = hidden + "deleted"

func usedCoupon(obj object) object {
	if obj["object"] == "checkout.session" {
		return mapParam(obj, hidden+"coupon")
	}
	return mapParam(mapParam(obj, "discount"), "coupon")
}

func (f *Fake) markCouponDeleted(id string) {
	for _, obj := range f.data.Objects {
		if c := usedCoupon(obj); c != nil && c["id"] == id {
			c[couponDeleted] = true
		}
	}
}

func (f *Fake) keepDeletedCoupon(obj object, parts []string) {
	if len(parts) < 2 || parts[1] != "coupon" {
		return
	}
	var holder, used object
	switch {
	case obj["object"] == "discount" && parts[0] == "source":
		d, _ := f.findDiscount(str(obj, "id"))
		holder, used = mapParam(obj, "source"), mapParam(d, "coupon")
	case obj["object"] == "checkout.session" && parts[0] == "discounts":
		if discounts := listParam(obj["discounts"]); len(discounts) == 1 {
			holder, _ = discounts[0].(object)
			used = usedCoupon(f.data.Objects[str(obj, "id")])
		}
	}
	if used == nil || holder["coupon"] != used["id"] {
		return
	}
	if used[couponDeleted] == true || f.data.Objects[str(used, "id")] == nil {
		holder["coupon"] = f.render(used)
	}
}

func (f *Fake) chargesOf(intent string) object {
	return f.children("ch", "charge", "payment_intent", intent, "/v1/charges?payment_intent="+intent)
}

func (f *Fake) refundsOf(charge string) object {
	return f.children("re", "refund", "charge", charge, "/v1/charges/"+charge+"/refunds")
}

func (f *Fake) invoicePayments(invoice object) object {
	payments := []any{}
	if intent := f.data.Objects[str(invoice, "payment_intent")]; intent != nil {
		amount := jsonInt(intent["amount"])
		status, paidAt, paid := "open", any(nil), any(nil)
		if invoice["paid"] == true {
			status, paidAt, paid = "paid", mapParam(invoice, "status_transitions")["paid_at"], amount
		}
		id := str(invoice, "id")
		payments = append(payments, object{
			"id": "inpay_" + strings.TrimPrefix(id, "in_"), "object": "invoice_payment", "amount_paid": paid, "amount_requested": amount,
			"created": intent["created"], "currency": intent["currency"], "invoice": id, "is_default": true, "livemode": false, "status": status,
			"payment":            object{"type": "payment_intent", "payment_intent": intent["id"]},
			"status_transitions": object{"canceled_at": nil, "paid_at": paidAt},
		})
	}
	return object{"object": "list", "data": payments, "has_more": false, "url": "/v1/invoice_payments?invoice=" + str(invoice, "id")}
}

func (f *Fake) confirmationSecret(invoice object) any {
	intent := f.data.Objects[str(invoice, "payment_intent")]
	if intent == nil {
		return nil
	}
	return object{"type": "payment_intent", "client_secret": intent["client_secret"]}
}

func (f *Fake) findDiscount(id string) (object, bool) {
	var first string
	for holder, obj := range f.data.Objects {
		if mapParam(obj, "discount")["id"] == id && f.visible(obj) && (first == "" || holder < first) {
			first = holder
		}
	}
	return mapParam(f.data.Objects[first], "discount"), first != ""
}
