package paypal

import (
	"time"
)

var protection = object{"status": "ELIGIBLE", "dispute_categories": []any{"ITEM_NOT_RECEIVED", "UNAUTHORIZED_TRANSACTION"}}

func fee(cur string, n int64) int64 {
	fixed := int64(49)
	if zeroDecimal[cur] {
		fixed = 0
	}
	return (n*349+5000)/10000 + fixed
}

func (f *Fake) newCapture(o, unit object, cur string, n int64, auth string) object {
	c := object{"id": f.newID("capture"), "status": "COMPLETED", "amount": moneyOf(cur, n), "final_capture": true,
		"seller_protection": copyValue(protection), "create_time": f.now(), "update_time": f.now(),
		"supplementary_data": object{"related_ids": object{"order_id": o["id"]}}, hidden + "order": o["id"]}
	if paid := fee(cur, n); n > 0 {
		c["seller_receivable_breakdown"] = object{"gross_amount": moneyOf(cur, n), "paypal_fee": moneyOf(cur, paid), "net_amount": moneyOf(cur, n-paid)}
	}
	for _, k := range []string{"invoice_id", "custom_id"} {
		if v := str(unit, k); v != "" {
			c[k] = v
		}
	}
	if auth != "" {
		c[hidden+"authorization"] = auth
		c["supplementary_data"].(object)["related_ids"].(object)["authorization_id"] = auth
	}
	if o[hidden+"funding"] == "denied" {
		c["status"] = "DECLINED"
		delete(c, "seller_receivable_breakdown")
	}
	f.data.Captures[c["id"].(string)] = c
	return c
}

func (f *Fake) newAuthorization(o, unit object, cur string, n int64) object {
	a := object{"id": f.newID("authorization"), "status": "CREATED", "amount": moneyOf(cur, n),
		"seller_protection": copyValue(protection), "expiration_time": f.clock().Add(29 * 24 * time.Hour).Format(time.RFC3339),
		"create_time": f.now(), "update_time": f.now(),
		"supplementary_data": object{"related_ids": object{"order_id": o["id"]}}, hidden + "order": o["id"], hidden + "captured": int64(0)}
	for _, k := range []string{"invoice_id", "custom_id"} {
		if v := str(unit, k); v != "" {
			a[k] = v
		}
	}
	f.data.Authorizations[a["id"].(string)] = a
	return a
}

func (f *Fake) renderCapture(c object) object {
	out := visible(c)
	self := f.apiHost() + "/v2/payments/captures/" + c["id"].(string)
	links := []any{link(self, "self", "GET")}
	if c["status"] == "COMPLETED" || c["status"] == "PARTIALLY_REFUNDED" {
		links = append(links, link(self+"/refund", "refund", "POST"))
	}
	if auth, _ := c[hidden+"authorization"].(string); auth != "" {
		links = append(links, link(f.apiHost()+"/v2/payments/authorizations/"+auth, "up", "GET"))
	} else {
		links = append(links, link(f.apiHost()+"/v2/checkout/orders/"+c[hidden+"order"].(string), "up", "GET"))
	}
	out["links"] = links
	return out
}

func (f *Fake) renderRefund(r object) object {
	out := visible(r)
	out["links"] = []any{
		link(f.apiHost()+"/v2/payments/refunds/"+r["id"].(string), "self", "GET"),
		link(f.apiHost()+"/v2/payments/captures/"+r[hidden+"capture"].(string), "up", "GET"),
	}
	return out
}

func (f *Fake) renderAuthorization(a object) object {
	out := visible(a)
	self := f.apiHost() + "/v2/payments/authorizations/" + a["id"].(string)
	links := []any{link(self, "self", "GET")}
	if a["status"] == "CREATED" || a["status"] == "PARTIALLY_CAPTURED" {
		links = append(links, link(self+"/capture", "capture", "POST"), link(self+"/void", "void", "POST"), link(self+"/reauthorize", "reauthorize", "POST"))
	}
	links = append(links, link(f.apiHost()+"/v2/checkout/orders/"+a[hidden+"order"].(string), "up", "GET"))
	out["links"] = links
	return out
}

func (f *Fake) getPayment(kind, id string) (object, *apiError) {
	switch kind {
	case "capture":
		if c, ok := f.data.Captures[id]; ok {
			return f.renderCapture(c), nil
		}
	case "refund":
		if r, ok := f.data.Refunds[id]; ok {
			return f.renderRefund(r), nil
		}
	case "authorization":
		if a, ok := f.data.Authorizations[id]; ok {
			return f.renderAuthorization(a), nil
		}
	}
	return nil, notFound()
}

func minimal(o object) object {
	return object{"id": o["id"], "status": o["status"], "links": o["links"]}
}

func intOf(v any) int64 {
	switch v := v.(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	case interface{ Int64() (int64, error) }:
		n, _ := v.Int64()
		return n
	}
	return 0
}

var refundSpec = spec{"amount": money, "custom_id": nil, "invoice_id": nil, "note_to_payer": nil}

func (f *Fake) refund(id string, body any, full bool) (object, *apiError) {
	if err := check(body, refundSpec, ""); err != nil {
		return nil, err
	}
	c, ok := f.data.Captures[id]
	if !ok {
		return nil, notFound()
	}
	req := obj(body)
	switch c["status"] {
	case "COMPLETED", "PARTIALLY_REFUNDED":
	case "REFUNDED":
		return nil, unprocessable("CAPTURE_FULLY_REFUNDED", "The capture has already been fully refunded.")
	default:
		return nil, unprocessable("TRANSACTION_REFUSED", "The request was refused: a capture with status "+c["status"].(string)+" can't be refunded.")
	}
	cur, total, _ := amount(c["amount"], "")
	refunded := intOf(c[hidden+"refunded"])
	n := total - refunded
	if req["amount"] != nil {
		rc, rn, err := amount(req["amount"], "/amount")
		if err != nil {
			return nil, err
		}
		if rc != cur {
			return nil, unprocessable("REFUND_CAPTURE_CURRENCY_MISMATCH", "Refund must be in the same currency as the capture.")
		}
		if rn <= 0 {
			return nil, failure(422, "UNPROCESSABLE_ENTITY", detail("/amount/value", "body", "INVALID_PARAMETER_VALUE", "The value of a field is invalid."))
		}
		if rn > n {
			return nil, unprocessable("REFUND_AMOUNT_EXCEEDED", "The refund amount must be less than or equal to the capture amount that has not yet been refunded.")
		}
		n = rn
	}
	r := object{"id": f.newID("refund"), "status": "COMPLETED", "amount": moneyOf(cur, n),
		"seller_payable_breakdown": object{"gross_amount": moneyOf(cur, n), "paypal_fee": moneyOf(cur, 0), "net_amount": moneyOf(cur, n),
			"total_refunded_amount": moneyOf(cur, refunded+n)},
		"create_time": f.now(), "update_time": f.now(), hidden + "capture": id}
	for _, k := range []string{"invoice_id", "custom_id", "note_to_payer"} {
		if v := str(req, k); v != "" {
			r[k] = v
		} else if v := str(c, k); v != "" && k != "note_to_payer" {
			r[k] = v
		}
	}
	f.data.Refunds[r["id"].(string)] = r
	c[hidden+"refunds"] = append(list(c[hidden+"refunds"]), r["id"])
	c[hidden+"refunded"] = refunded + n
	c["status"] = "PARTIALLY_REFUNDED"
	if refunded+n == total {
		c["status"] = "REFUNDED"
	}
	c["update_time"] = f.now()
	f.emitPayment("PAYMENT.CAPTURE.REFUNDED", r)
	out := f.renderRefund(r)
	if full {
		return out, nil
	}
	return minimal(out), nil
}

var authCaptureSpec = spec{"amount": money, "invoice_id": nil, "final_capture": nil, "note_to_payer": nil, "soft_descriptor": nil}

func (f *Fake) captureAuthorization(id string, body any, full bool) (object, *apiError) {
	if err := check(body, authCaptureSpec, ""); err != nil {
		return nil, err
	}
	a, ok := f.data.Authorizations[id]
	if !ok {
		return nil, notFound()
	}
	req := obj(body)
	switch a["status"] {
	case "CREATED", "PARTIALLY_CAPTURED":
	case "VOIDED":
		return nil, unprocessable("AUTHORIZATION_VOIDED", "A voided authorization cannot be captured or reauthorized.")
	default:
		return nil, unprocessable("AUTHORIZATION_ALREADY_CAPTURED", "Authorization has been previously captured and hence cannot be captured again.")
	}
	cur, total, _ := amount(a["amount"], "")
	captured := intOf(a[hidden+"captured"])
	n := total - captured
	if req["amount"] != nil {
		rc, rn, err := amount(req["amount"], "/amount")
		if err != nil {
			return nil, err
		}
		if rc != cur {
			return nil, unprocessable("CURRENCY_MISMATCH", "Currency of capture must be the same as currency of authorization.")
		}
		if rn > n {
			return nil, unprocessable("MAX_CAPTURE_AMOUNT_EXCEEDED", "Capture amount exceeds allowable limit.")
		}
		n = rn
	}
	final := false
	switch req["final_capture"] {
	case nil, false:
	case true:
		final = true
	default:
		return nil, invalidValue("/final_capture", req["final_capture"])
	}
	o := f.data.Orders[a[hidden+"order"].(string)]
	unit := object{"custom_id": a["custom_id"], "invoice_id": a["invoice_id"]}
	if inv := str(req, "invoice_id"); inv != "" {
		unit["invoice_id"] = inv
	}
	if inv := str(unit, "invoice_id"); inv != "" && f.invoiceUsed(inv) {
		return nil, unprocessable("DUPLICATE_INVOICE_ID", "Duplicate Invoice ID detected. To avoid a potential duplicate transaction your account setting requires that Invoice Id be unique for each transaction.")
	}
	c := f.newCapture(o, unit, cur, n, id)
	c["final_capture"] = final
	if note := str(req, "note_to_payer"); note != "" {
		c["note_to_payer"] = note
	}
	for _, u := range list(o["purchase_units"]) {
		if contains(strs(obj(u)[hidden+"authorizations"]), id) {
			obj(u)[hidden+"captures"] = append(list(obj(u)[hidden+"captures"]), c["id"])
		}
	}
	if c["status"] != "DECLINED" {
		a[hidden+"captured"] = captured + n
		a["status"] = "PARTIALLY_CAPTURED"
		if final || captured+n == total {
			a["status"] = "CAPTURED"
		}
	}
	a["update_time"] = f.now()
	typ := "PAYMENT.CAPTURE.COMPLETED"
	if c["status"] == "DECLINED" {
		typ = "PAYMENT.CAPTURE.DENIED"
	}
	f.emitPayment(typ, c)
	out := f.renderCapture(c)
	if full {
		return out, nil
	}
	return minimal(out), nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func (f *Fake) voidAuthorization(id string, body any, full bool) (object, *apiError) {
	if err := check(body, spec{}, ""); err != nil {
		return nil, err
	}
	a, ok := f.data.Authorizations[id]
	if !ok {
		return nil, notFound()
	}
	switch a["status"] {
	case "CREATED", "PARTIALLY_CAPTURED":
	case "VOIDED":
		return nil, unprocessable("PREVIOUSLY_VOIDED", "Authorization has been previously voided and hence cannot be voided again.")
	default:
		return nil, unprocessable("PREVIOUSLY_CAPTURED", "Authorization has been previously captured and hence cannot be voided.")
	}
	a["status"] = "VOIDED"
	a["update_time"] = f.now()
	f.emitPayment("PAYMENT.AUTHORIZATION.VOIDED", a)
	if !full {
		return nil, nil
	}
	return f.renderAuthorization(a), nil
}
