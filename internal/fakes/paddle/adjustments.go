package paddle

import (
	"fmt"
	"net/url"
)

var adjustmentSpec = spec{"action": nil, "transaction_id": nil, "reason": nil, "type": nil,
	"items": []spec{{"item_id": nil, "type": nil, "amount": nil}}, "tax_mode": nil}

var adjustmentFilters = map[string]bool{"id": true, "transaction_id": true, "subscription_id": true, "customer_id": true, "action": true, "status": true}

func (f *Fake) adjustments(q request) result {
	switch q.method {
	case "GET":
		keep := func(o object, query url.Values) (bool, *apiError) {
			return inList(query, "id", str(o, "id")) && inList(query, "transaction_id", str(o, "transaction_id")) &&
				inList(query, "subscription_id", str(o, "subscription_id")) && inList(query, "customer_id", str(o, "customer_id")) &&
				inList(query, "action", str(o, "action")) && inList(query, "status", str(o, "status")), nil
		}
		return f.page(q, f.ofKind("adj"), adjustmentFilters, keep, visible)
	case "POST":
		return f.refund(q.body)
	}
	return failed(routeMissing(q.method, q.path))
}

func (f *Fake) refund(body any) result {
	if err := check(body, adjustmentSpec); err != nil {
		return failed(err)
	}
	b := obj(body)
	if b == nil {
		return failed(invalidField("action", "is required"))
	}
	for _, k := range []string{"action", "transaction_id", "reason"} {
		if b[k] == nil || b[k] == "" {
			return failed(invalidField(k, "is required"))
		}
	}
	if b["action"] != "refund" {
		return failed(unsupported("action", fmt.Sprintf("adjustments with action %v (refund)", b["action"])))
	}
	if b["tax_mode"] != nil && b["tax_mode"] != "internal" {
		return failed(unsupported("tax_mode", fmt.Sprintf("tax_mode %v", b["tax_mode"])))
	}
	if err := oneOf(b, "type", "full", "partial"); err != nil {
		return failed(err)
	}
	t, err := f.get("txn", str(b, "transaction_id"))
	if err != nil {
		return failed(err)
	}
	if t["status"] != "completed" {
		return failed(requestError(400, "adjustment_transaction_invalid_status", fmt.Sprintf("transaction %s is %s; only a completed transaction can be refunded", t["id"], t["status"])))
	}
	lines := map[string]object{}
	var order []string
	for _, l := range list(f.details(t)["line_items"]) {
		line := obj(l)
		lines[str(line, "id")] = line
		order = append(order, str(line, "id"))
	}
	refunded := obj(t[hidden+"refunds"])
	if refunded == nil {
		refunded = object{}
	}
	left := func(id string) int64 {
		return amountOf(obj(lines[id]["totals"])["total"]) - amountOf(refunded[id])
	}
	type part struct {
		id, typ string
		n       int64
	}
	var parts []part
	if b["type"] == "full" {
		if b["items"] != nil {
			return failed(invalidField("items", "must be empty for a full refund"))
		}
		for _, id := range order {
			if n := left(id); n > 0 {
				parts = append(parts, part{id, "full", n})
			}
		}
	} else {
		if len(list(b["items"])) == 0 {
			return failed(invalidField("items", "is required unless type is full"))
		}
		for i, it := range list(b["items"]) {
			item := obj(it)
			at := fmt.Sprintf("items[%d]", i)
			id := str(item, "item_id")
			if lines[id] == nil {
				return failed(invalidField(at+".item_id", fmt.Sprintf("%s is not a line item of transaction %s", id, t["id"])))
			}
			if err := oneOf(item, "type", "full", "partial"); err != nil || item["type"] == nil {
				return failed(invalidField(at+".type", "must be one of: full, partial"))
			}
			n := left(id)
			if item["type"] == "partial" {
				var valid bool
				if n2, ok := amount(item["amount"]); ok && n2 > 0 {
					valid = n2 <= n
					n = n2
				}
				if !valid {
					return failed(invalidField(at+".amount", fmt.Sprintf("must be a positive amount no more than what is left to refund (%d)", left(id))))
				}
			} else if item["amount"] != nil {
				return failed(invalidField(at+".amount", "must be empty for a full refund of an item"))
			}
			if n <= 0 {
				return failed(invalidField(at+".item_id", fmt.Sprintf("%s has nothing left to refund", id)))
			}
			parts = append(parts, part{id, str(item, "type"), n})
		}
	}
	if len(parts) == 0 {
		return failed(requestError(400, "adjustment_amount_above_remaining_allowed", fmt.Sprintf("transaction %s has nothing left to refund", t["id"])))
	}
	cur := str(t, "currency_code")
	var total int64
	var items []any
	for _, p := range parts {
		total += p.n
		refunded[p.id] = itoa(amountOf(refunded[p.id]) + p.n)
		items = append(items, object{"id": f.newID("adjitm"), "item_id": p.id, "type": p.typ, "amount": itoa(p.n), "proration": nil,
			"totals": object{"subtotal": itoa(p.n), "tax": "0", "total": itoa(p.n)}})
	}
	grand := amountOf(obj(f.details(t)["totals"])["grand_total"])
	share := int64(0)
	if grand > 0 {
		share = fee(grand) * total / grand
	}
	typ := "partial"
	if b["type"] == "full" {
		typ = "full"
	}
	a := object{"id": f.newID("adj"), "action": "refund", "type": typ, "transaction_id": t["id"], "subscription_id": t["subscription_id"],
		"customer_id": t["customer_id"], "reason": b["reason"], "credit_applied_to_balance": nil, "currency_code": cur,
		"status": "pending_approval", "items": items,
		"totals":         object{"subtotal": itoa(total), "tax": "0", "total": itoa(total), "fee": itoa(share), "earnings": itoa(total - share), "currency_code": cur},
		"payout_totals":  object{"subtotal": itoa(total), "tax": "0", "total": itoa(total), "fee": itoa(share), "earnings": itoa(total - share), "currency_code": cur},
		"tax_rates_used": []any{object{"tax_rate": "0", "totals": object{"subtotal": itoa(total), "tax": "0", "total": itoa(total)}}},
		"created_at":     f.now(), "updated_at": f.now()}
	t[hidden+"refunds"] = refunded
	t[hidden+"refunded"] = itoa(amountOf(t[hidden+"refunded"]) + total)
	f.data.Objects[a["id"].(string)] = a
	answer := visible(a)
	f.emit("adjustment.created", visible(a))
	a["status"] = "approved"
	f.emit("adjustment.updated", visible(a))
	return created(answer)
}
