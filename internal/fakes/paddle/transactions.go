package paddle

import (
	"fmt"
	"net/url"
)

var (
	itemSpec        = spec{"price_id": nil, "quantity": nil, "price": free}
	transactionSpec = spec{"items": []spec{itemSpec}, "customer_id": nil, "address_id": nil, "business_id": nil,
		"currency_code": nil, "collection_mode": nil, "custom_data": free, "checkout": spec{"url": nil}, "status": nil,
		"discount_id": nil, "billing_details": free, "billing_period": free}
	previewSpec = spec{"items": []spec{{"price_id": nil, "quantity": nil, "include_in_totals": nil, "price": free}},
		"customer_id": nil, "address_id": nil, "business_id": nil, "currency_code": nil, "discount_id": nil,
		"customer_ip_address": nil, "address": spec{"country_code": nil, "postal_code": nil}, "ignore_trials": nil}
)

var paymentMethods = []any{"apple_pay", "card", "google_pay", "paypal"}

func (f *Fake) transactions(q request) result {
	p := q.parts
	switch {
	case len(p) == 1 && q.method == "POST":
		return f.createTransaction(q)
	case len(p) == 1 && q.method == "GET":
		inc, err := includes(q.query, "address", "business", "customer")
		if err != nil {
			return failed(err)
		}
		keep := func(o object, query url.Values) (bool, *apiError) {
			return inList(query, "id", str(o, "id")) && inList(query, "status", str(o, "status")) &&
				inList(query, "customer_id", str(o, "customer_id")) && inList(query, "subscription_id", str(o, "subscription_id")) &&
				inList(query, "origin", str(o, "origin")) && inList(query, "invoice_number", str(o, "invoice_number")) &&
				inList(query, "collection_mode", str(o, "collection_mode")), nil
		}
		allowed := map[string]bool{"id": true, "status": true, "customer_id": true, "subscription_id": true, "origin": true,
			"invoice_number": true, "collection_mode": true, "include": true}
		return f.page(q, f.ofKind("txn"), allowed, keep, func(o object) object { return f.renderTransaction(o, inc) })
	case len(p) == 2 && q.method == "GET":
		t, err := f.get("txn", p[1])
		if err != nil {
			return failed(err)
		}
		inc, err := includes(q.query, "address", "business", "customer")
		if err != nil {
			return failed(err)
		}
		return ok(f.renderTransaction(t, inc))
	case len(p) == 2 && q.method == "PATCH":
		return f.updateTransaction(q, p[1])
	}
	return failed(routeMissing(q.method, q.path))
}

func (f *Fake) items(raw []any, currencyCode string, field string) ([]any, string, *apiError) {
	if len(raw) == 0 {
		return nil, "", invalidField(field, "must contain at least one item")
	}
	var out []any
	var cycle any
	for i, it := range raw {
		item := obj(it)
		at := fmt.Sprintf("%s[%d]", field, i)
		if item["price"] != nil {
			return nil, "", unsupported(at+".price", "non-catalog prices; create the price and pass price_id")
		}
		price, err := f.get("pri", str(item, "price_id"))
		if err != nil {
			if str(item, "price_id") == "" {
				return nil, "", invalidField(at+".price_id", "is required")
			}
			return nil, "", err
		}
		if price["status"] != "active" {
			return nil, "", invalidField(at+".price_id", "price "+price["id"].(string)+" is archived")
		}
		qty := int64(1)
		if item["quantity"] != nil {
			n, valid := intOf(item["quantity"])
			if !valid {
				return nil, "", invalidField(at+".quantity", "must be an integer")
			}
			qty = n
		}
		bounds := obj(price["quantity"])
		lo, _ := intOf(bounds["minimum"])
		hi, _ := intOf(bounds["maximum"])
		if kept := item[hidden+"kept"] == true; !kept && (qty < lo || qty > hi) {
			return nil, "", invalidField(at+".quantity", fmt.Sprintf("must be between %d and %d for price %s", lo, hi, price["id"]))
		}
		cur := str(obj(price["unit_price"]), "currency_code")
		if currencyCode == "" {
			currencyCode = cur
		}
		if cur != currencyCode {
			return nil, "", unsupported(at+".price_id", fmt.Sprintf("converting %s prices to %s; use prices in the transaction's currency", cur, currencyCode))
		}
		if bc := price["billing_cycle"]; bc != nil {
			if cycle != nil && !sameCycle(cycle, bc) {
				return nil, "", unsupported(at+".price_id", "recurring items on different billing cycles in one transaction")
			}
			cycle = bc
		}
		out = append(out, object{"price_id": price["id"], "price": visible(price), "quantity": qty, "proration": nil,
			hidden + "trial": price["trial_period"] != nil})
	}
	return out, currencyCode, nil
}

func (f *Fake) lines(items []any) []any {
	for _, it := range items {
		obj(it)[hidden+"line"] = f.newID("txnitm")
	}
	return items
}

func sameCycle(a, b any) bool {
	x, y := obj(a), obj(b)
	fx, _ := intOf(x["frequency"])
	fy, _ := intOf(y["frequency"])
	return x["interval"] == y["interval"] && fx == fy
}

func (f *Fake) parties(t, b object) *apiError {
	for _, k := range []string{"customer_id", "address_id", "business_id"} {
		if v, present := b[k]; present {
			t[k] = v
		}
	}
	customer := str(t, "customer_id")
	if customer != "" {
		if _, err := f.get("ctm", customer); err != nil {
			return err
		}
	}
	for _, k := range []struct{ field, prefix string }{{"address_id", "add"}, {"business_id", "biz"}} {
		id := str(t, k.field)
		if id == "" {
			continue
		}
		o, err := f.get(k.prefix, id)
		if err != nil {
			return err
		}
		if customer == "" || o["customer_id"] != customer {
			return invalidField(k.field, fmt.Sprintf("%s does not belong to customer %s", id, customer))
		}
	}
	return nil
}

func checkTransactionBody(b object) *apiError {
	if err := oneOf(b, "collection_mode", "automatic", "manual"); err != nil {
		return err
	}
	if b["collection_mode"] == "manual" {
		return unsupported("collection_mode", "collection_mode manual (invoicing)")
	}
	for _, k := range []string{"discount_id", "billing_details", "billing_period"} {
		if b[k] != nil {
			return unsupported(k, k+" on a transaction")
		}
	}
	if v, present := b["custom_data"]; present && v != nil && obj(v) == nil {
		return invalidField("custom_data", "must be an object or null")
	}
	if c := obj(b["checkout"]); c != nil && c["url"] != nil {
		u, err := url.Parse(str(c, "url"))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return invalidField("checkout.url", "must be an http or https URL")
		}
	}
	return nil
}

func (f *Fake) createTransaction(q request) result {
	if err := check(q.body, transactionSpec); err != nil {
		return failed(err)
	}
	b := obj(q.body)
	if b == nil {
		return failed(invalidField("items", "is required"))
	}
	if err := checkTransactionBody(b); err != nil {
		return failed(err)
	}
	if b["status"] != nil {
		return failed(unsupported("status", "creating a transaction with a status (billed)"))
	}
	inc, err := includes(q.query, "address", "business", "customer")
	if err != nil {
		return failed(err)
	}
	if b["items"] == nil {
		return failed(invalidField("items", "is required"))
	}
	if cur := str(b, "currency_code"); cur != "" && !currency.MatchString(cur) {
		return failed(invalidField("currency_code", "must be a three-letter currency code"))
	}
	items, cur, err := f.items(list(b["items"]), str(b, "currency_code"), "items")
	if err != nil {
		return failed(err)
	}
	t := object{"id": f.newID("txn"), "status": "draft", "customer_id": nil, "address_id": nil, "business_id": nil,
		"custom_data": nil, "currency_code": cur, "origin": "api", "subscription_id": nil, "invoice_id": nil,
		"invoice_number": nil, "collection_mode": "automatic", "discount_id": nil, "billing_details": nil,
		"billing_period": nil, "items": f.lines(items), "payments": []any{}, "created_at": f.now(), "updated_at": f.now(),
		"billed_at": nil, "revised_at": nil, hidden + "checkout": str(obj(b["checkout"]), "url")}
	if v := b["custom_data"]; v != nil {
		t["custom_data"] = copyValue(v)
	}
	if err := f.parties(t, b); err != nil {
		return failed(err)
	}
	f.data.Objects[t["id"].(string)] = t
	f.emit("transaction.created", f.renderTransaction(t, nil))
	if f.readyUp(t) {
		f.emit("transaction.ready", f.renderTransaction(t, nil))
	}
	return created(f.renderTransaction(t, inc))
}

func (f *Fake) readyUp(t object) bool {
	if t["status"] == "draft" && str(t, "customer_id") != "" && str(t, "address_id") != "" && len(list(t["items"])) > 0 {
		t["status"] = "ready"
		return true
	}
	return false
}

func (f *Fake) updateTransaction(q request, id string) result {
	t, err := f.get("txn", id)
	if err != nil {
		return failed(err)
	}
	if err := check(q.body, transactionSpec); err != nil {
		return failed(err)
	}
	b := obj(q.body)
	if err := checkTransactionBody(b); err != nil {
		return failed(err)
	}
	inc, err := includes(q.query, "address", "business", "customer")
	if err != nil {
		return failed(err)
	}
	if t["status"] != "draft" && t["status"] != "ready" {
		return failed(requestError(400, "transaction_immutable", fmt.Sprintf("transaction %s cannot be changed: its status is %s", id, t["status"])))
	}
	next := copyValue(t).(object)
	if b["items"] != nil {
		items, cur, err := f.items(list(b["items"]), str(b, "currency_code"), "items")
		if err != nil {
			return failed(err)
		}
		next["items"], next["currency_code"] = f.lines(items), cur
	}
	if err := f.parties(next, b); err != nil {
		return failed(err)
	}
	if v, present := b["custom_data"]; present {
		next["custom_data"] = copyValue(v)
	}
	if c := obj(b["checkout"]); c != nil {
		next[hidden+"checkout"] = str(c, "url")
	}
	canceled := false
	if s, present := b["status"]; present {
		if s != "canceled" {
			return failed(unsupported("status", fmt.Sprintf("status %v (canceled)", s)))
		}
		next["status"], canceled = "canceled", true
	}
	next["updated_at"] = f.now()
	f.data.Objects[id] = next
	f.emit("transaction.updated", f.renderTransaction(next, nil))
	if canceled {
		f.emit("transaction.canceled", f.renderTransaction(next, nil))
	} else if f.readyUp(next) {
		f.emit("transaction.ready", f.renderTransaction(next, nil))
	}
	return ok(f.renderTransaction(next, inc))
}

func (f *Fake) checkoutURL(t object) any {
	if t["collection_mode"] != "automatic" {
		return nil
	}
	link := str(t, hidden+"checkout")
	if link == "" {
		link = f.cfg.DefaultPaymentLink
	}
	if link == "" {
		link = f.baseURL() + "/pay"
	}
	u, err := url.Parse(link)
	if err != nil {
		return nil
	}
	v := u.Query()
	v.Set("_ptxn", t["id"].(string))
	u.RawQuery = v.Encode()
	return u.String()
}

func (f *Fake) renderTransaction(t object, inc map[string]bool) object {
	out := visible(t)
	var items []any
	for _, it := range list(t["items"]) {
		items = append(items, visible(obj(it)))
	}
	out["items"] = items
	out["details"] = f.details(t)
	out["checkout"] = object{"url": f.checkoutURL(t)}
	out["available_payment_methods"] = paymentMethods
	for _, k := range []string{"address", "business", "customer"} {
		if inc[k] {
			out[k] = nil
			if o, found := f.data.Objects[str(t, k+"_id")]; found {
				out[k] = visible(o)
			}
		}
	}
	return out
}

func fee(total int64) int64 {
	if total == 0 {
		return 0
	}
	return (total*5+50)/100 + 50
}

func lineTotal(item object) (unit, total int64) {
	unit = amountOf(obj(obj(item["price"])["unit_price"])["amount"])
	qty, _ := intOf(item["quantity"])
	if trial, _ := item[hidden+"trial"].(bool); trial {
		return unit, 0
	}
	return unit, unit * qty
}

func totals(sub int64, cur string) object {
	return object{"subtotal": itoa(sub), "discount": "0", "tax": "0", "total": itoa(sub)}
}

func (f *Fake) details(t object) object {
	cur := str(t, "currency_code")
	var lines []any
	var sum int64
	for _, it := range list(t["items"]) {
		item := obj(it)
		unit, total := lineTotal(item)
		sum += total
		price := obj(item["price"])
		product := f.data.Objects[str(price, "product_id")]
		lines = append(lines, object{"id": item[hidden+"line"], "price_id": item["price_id"], "quantity": item["quantity"],
			"proration": item["proration"], "tax_rate": "0", "unit_totals": totals(unit, cur), "totals": totals(total, cur),
			"product": visible(product)})
	}
	credit := amountOf(t[hidden+"credit"])
	grand := max(0, sum-credit)
	paid := t["status"] == "paid" || t["status"] == "completed"
	tot := object{"subtotal": itoa(sum), "discount": "0", "tax": "0", "total": itoa(sum), "credit": itoa(min(credit, sum)),
		"credit_to_balance": itoa(max(0, credit-sum)), "balance": itoa(grand), "grand_total": itoa(grand),
		"grand_total_tax": "0", "fee": nil, "earnings": nil, "currency_code": cur}
	d := object{"tax_rates_used": []any{object{"tax_rate": "0", "totals": totals(sum, cur)}}, "totals": tot,
		"adjusted_totals": nil, "payout_totals": nil, "adjusted_payout_totals": nil, "line_items": lines}
	if paid {
		fe := fee(grand)
		tot["fee"], tot["earnings"], tot["balance"] = itoa(fe), itoa(grand-fe), "0"
		refunded := amountOf(t[hidden+"refunded"])
		d["payout_totals"] = object{"subtotal": itoa(sum), "discount": "0", "tax": "0", "total": itoa(sum), "credit": tot["credit"],
			"credit_to_balance": tot["credit_to_balance"], "balance": "0", "grand_total": itoa(grand), "fee": itoa(fe),
			"earnings": itoa(grand - fe), "currency_code": cur, "fee_rate": "0.05", "exchange_rate": "1"}
		d["adjusted_totals"] = object{"subtotal": itoa(sum - refunded), "tax": "0", "total": itoa(sum - refunded),
			"grand_total": itoa(grand - refunded), "fee": itoa(fe), "earnings": itoa(grand - fe - refunded), "currency_code": cur}
		d["adjusted_payout_totals"] = object{"subtotal": itoa(sum - refunded), "tax": "0", "total": itoa(sum - refunded),
			"fee": itoa(fe), "chargeback_fee": object{"amount": "0", "original": nil}, "earnings": itoa(grand - fe - refunded), "currency_code": cur}
	}
	return d
}

func (f *Fake) previewTransaction(q request) result {
	if len(q.query) > 0 {
		return failed(unsupported("include", "query parameters on a preview"))
	}
	if err := check(q.body, previewSpec); err != nil {
		return failed(err)
	}
	b := obj(q.body)
	if b == nil || b["items"] == nil {
		return failed(invalidField("items", "is required"))
	}
	if b["discount_id"] != nil {
		return failed(unsupported("discount_id", "discounts"))
	}
	var raw []any
	excluded := map[int]bool{}
	for i, it := range list(b["items"]) {
		item := copyValue(obj(it)).(object)
		if v, present := item["include_in_totals"]; present {
			if v == false {
				excluded[i] = true
			}
			delete(item, "include_in_totals")
		}
		raw = append(raw, item)
	}
	items, cur, err := f.items(raw, str(b, "currency_code"), "items")
	if err != nil {
		return failed(err)
	}
	t := object{"currency_code": cur, "status": "draft"}
	if b["ignore_trials"] == true {
		for _, it := range items {
			obj(it)[hidden+"trial"] = false
		}
	}
	var counted []any
	var shown []any
	for i, it := range items {
		item := obj(it)
		if !excluded[i] {
			counted = append(counted, item)
		}
		shown = append(shown, object{"price": item["price"], "quantity": item["quantity"], "include_in_totals": !excluded[i], "proration": nil})
	}
	t["items"] = counted
	d := f.details(t)
	for _, l := range list(d["line_items"]) {
		delete(obj(l), "id")
	}
	pre := object{"customer_id": b["customer_id"], "address_id": b["address_id"], "business_id": b["business_id"],
		"currency_code": cur, "discount_id": nil, "customer_ip_address": b["customer_ip_address"], "address": b["address"],
		"ignore_trials": b["ignore_trials"] == true, "items": shown, "available_payment_methods": paymentMethods,
		"details": object{"tax_rates_used": d["tax_rates_used"], "totals": object{"subtotal": d["totals"].(object)["subtotal"],
			"discount": "0", "tax": "0", "total": d["totals"].(object)["total"]}, "line_items": d["line_items"]}}
	if pre["ignore_trials"] == false && b["ignore_trials"] == nil {
		pre["ignore_trials"] = false
	}
	return ok(pre)
}
