package paypal

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	nameSpec    = spec{"given_name": nil, "surname": nil, "full_name": nil}
	addressSpec = spec{"address_line_1": nil, "address_line_2": nil, "admin_area_2": nil, "admin_area_1": nil, "postal_code": nil, "country_code": nil}
	contextSpec = spec{"brand_name": nil, "locale": nil, "landing_page": nil, "shipping_preference": nil, "user_action": nil,
		"return_url": nil, "cancel_url": nil}
	experienceSpec = spec{"brand_name": nil, "locale": nil, "landing_page": nil, "shipping_preference": nil, "user_action": nil,
		"return_url": nil, "cancel_url": nil, "payment_method_preference": nil}
	itemSpec = spec{"name": nil, "unit_amount": money, "tax": money, "quantity": nil, "description": nil, "sku": nil, "url": nil,
		"category": nil, "image_url": nil, "upc": spec{"type": nil, "code": nil}}
	breakdownSpec = spec{"item_total": money, "shipping": money, "handling": money, "tax_total": money, "insurance": money,
		"shipping_discount": money, "discount": money}
	unitSpec = spec{"reference_id": nil, "description": nil, "custom_id": nil, "invoice_id": nil, "soft_descriptor": nil,
		"amount": spec{"currency_code": nil, "value": nil, "breakdown": breakdownSpec},
		"payee":  spec{"email_address": nil, "merchant_id": nil}, "items": []spec{itemSpec},
		"shipping": spec{"type": nil, "name": nameSpec, "address": addressSpec}}
	orderSpec = spec{"intent": nil, "purchase_units": []spec{unitSpec},
		"payer":               spec{"email_address": nil, "payer_id": nil, "name": nameSpec, "address": addressSpec},
		"payment_source":      spec{"paypal": spec{"experience_context": experienceSpec, "email_address": nil, "name": nameSpec, "address": addressSpec}},
		"application_context": contextSpec}
)

var merchant = object{"email_address": "merchant@example.com", "merchant_id": "DOPPELMERCHNT"}

func (f *Fake) createOrder(body any, full bool) (object, *apiError) {
	if err := check(body, orderSpec, ""); err != nil {
		return nil, err
	}
	req := obj(body)
	if req == nil {
		return nil, missingField("/intent")
	}
	intent := str(req, "intent")
	if intent == "" {
		return nil, missingField("/intent")
	}
	if intent != "CAPTURE" && intent != "AUTHORIZE" {
		return nil, invalidValue("/intent", intent)
	}
	units := list(req["purchase_units"])
	if len(units) == 0 {
		return nil, missingField("/purchase_units")
	}
	if len(units) > 10 {
		return nil, badRequest("/purchase_units", "INVALID_ARRAY_MAX_ITEMS", "The number of items in an array parameter is too large.")
	}
	refs := map[string]bool{}
	stored := make([]any, len(units))
	for i, u := range units {
		unit := copyValue(u).(object)
		at := fmt.Sprintf("/purchase_units/%d", i)
		ref := str(unit, "reference_id")
		if len(units) > 1 {
			if ref == "" {
				return nil, unprocessable("REFERENCE_ID_REQUIRED", "'reference_id' is required for each 'purchase_unit' if multiple 'purchase_unit' are provided.")
			}
			if refs[ref] {
				return nil, unprocessable("DUPLICATE_REFERENCE_ID", "`reference_id` must be unique if multiple `purchase_unit` are provided.")
			}
			refs[ref] = true
		}
		if ref == "" {
			unit["reference_id"] = "default"
		}
		if err := checkUnit(unit, at); err != nil {
			return nil, err
		}
		if unit["payee"] == nil {
			unit["payee"] = copyValue(merchant)
		}
		stored[i] = unit
	}
	o := object{"id": f.newID("order"), "intent": intent, "status": "CREATED", "purchase_units": stored,
		"create_time": f.now(), "update_time": f.now()}
	ctx := obj(req["application_context"])
	if ctx != nil {
		if err := checkContext(ctx, "/application_context", "LOGIN", "BILLING", "NO_PREFERENCE", "GUEST_CHECKOUT"); err != nil {
			return nil, err
		}
	}
	if source := obj(req["payment_source"]); source != nil {
		pp := obj(source["paypal"])
		if pp == nil {
			return nil, missingField("/payment_source/paypal")
		}
		if ec := obj(pp["experience_context"]); ec != nil {
			if err := checkContext(ec, "/payment_source/paypal/experience_context", "LOGIN", "GUEST_CHECKOUT", "NO_PREFERENCE"); err != nil {
				return nil, err
			}
			ctx = ec
		}
		o["status"] = "PAYER_ACTION_REQUIRED"
		o[hidden+"action"] = "payer-action"
		o[hidden+"buyer"] = str(pp, "email_address")
		o["payment_source"] = object{"paypal": object{}}
	} else {
		o[hidden+"action"] = "approve"
	}
	if p := obj(req["payer"]); p != nil {
		o["payer"] = copyValue(p)
		o[hidden+"buyer"] = str(p, "email_address")
	}
	for _, k := range []string{"return_url", "cancel_url", "shipping_preference", "brand_name"} {
		if v := str(ctx, k); v != "" {
			o[hidden+k] = v
		}
	}
	f.data.Orders[o["id"].(string)] = o
	if full {
		return f.renderOrder(o), nil
	}
	min := object{"id": o["id"], "status": o["status"], "links": f.orderLinks(o)}
	if o["payment_source"] != nil {
		min["payment_source"] = copyValue(o["payment_source"])
	}
	return min, nil
}

func checkContext(ctx object, at string, landing ...string) *apiError {
	if err := oneOf(ctx, "landing_page", at, landing...); err != nil {
		return err
	}
	if err := oneOf(ctx, "shipping_preference", at, "GET_FROM_FILE", "NO_SHIPPING", "SET_PROVIDED_ADDRESS"); err != nil {
		return err
	}
	if err := oneOf(ctx, "user_action", at, "CONTINUE", "PAY_NOW"); err != nil {
		return err
	}
	return oneOf(ctx, "payment_method_preference", at, "UNRESTRICTED", "IMMEDIATE_PAYMENT_REQUIRED")
}

var quantityPattern = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)

func checkUnit(unit object, at string) *apiError {
	amt := obj(unit["amount"])
	if amt == nil {
		return missingField(at + "/amount")
	}
	cur, total, err := requestedAmount(amt, at+"/amount", false)
	if err != nil {
		return err
	}
	if s := obj(unit["shipping"]); s != nil {
		if err := oneOf(s, "type", at+"/shipping", "SHIPPING", "PICKUP_IN_PERSON", "PICKUP_IN_STORE", "PICKUP_FROM_PERSON"); err != nil {
			return err
		}
	}
	part := func(name string) (int64, bool, *apiError) {
		b := obj(amt["breakdown"])
		if b == nil || b[name] == nil {
			return 0, false, nil
		}
		c, n, err := requestedAmount(b[name], at+"/amount/breakdown/"+name, true)
		if err != nil {
			return 0, false, err
		}
		if c != cur {
			return 0, false, unprocessable("CURRENCY_MISMATCH", "Should have same currency code.")
		}
		return n, true, nil
	}
	var sums = map[string]int64{}
	if b := obj(amt["breakdown"]); b != nil {
		sum := int64(0)
		for _, name := range []string{"item_total", "tax_total", "shipping", "handling", "insurance", "shipping_discount", "discount"} {
			n, _, err := part(name)
			if err != nil {
				return err
			}
			sums[name] = n
			if name == "shipping_discount" || name == "discount" {
				n = -n
			}
			sum += n
		}
		if sum != total {
			return failure(422, "UNPROCESSABLE_ENTITY", detail(at+"/amount/value", "body", "AMOUNT_MISMATCH",
				"Should equal item_total + tax_total + shipping + handling + insurance - shipping_discount - discount."))
		}
	}
	items := list(unit["items"])
	if len(items) == 0 {
		return nil
	}
	itemTotal, hasItemTotal, _ := part("item_total")
	if !hasItemTotal {
		return failure(422, "UNPROCESSABLE_ENTITY", detail(at+"/items", "body", "ITEM_TOTAL_REQUIRED",
			"If item details are specified (items.unit_amount and items.quantity) corresponding amount.breakdown.item_total is required."))
	}
	var sum, taxSum int64
	taxed := false
	for i, it := range items {
		item := obj(it)
		iat := fmt.Sprintf("%s/items/%d", at, i)
		if str(item, "name") == "" {
			return missingField(iat + "/name")
		}
		q := str(item, "quantity")
		if q == "" {
			return missingField(iat + "/quantity")
		}
		if !quantityPattern.MatchString(q) {
			return badRequest(iat+"/quantity", "INVALID_PARAMETER_SYNTAX", "The value of a field does not conform to the expected format.")
		}
		qty, _ := strconv.ParseInt(q, 10, 64)
		if item["unit_amount"] == nil {
			return missingField(iat + "/unit_amount")
		}
		c, n, err := requestedAmount(item["unit_amount"], iat+"/unit_amount", true)
		if err != nil {
			return err
		}
		if c != cur {
			return unprocessable("CURRENCY_MISMATCH", "Should have same currency code.")
		}
		sum += n * qty
		if item["tax"] != nil {
			c, n, err := requestedAmount(item["tax"], iat+"/tax", true)
			if err != nil {
				return err
			}
			if c != cur {
				return unprocessable("CURRENCY_MISMATCH", "Should have same currency code.")
			}
			taxed = true
			taxSum += n * qty
		}
		if err := oneOf(item, "category", iat, "DIGITAL_GOODS", "PHYSICAL_GOODS", "DONATION"); err != nil {
			return err
		}
	}
	if sum != itemTotal {
		return failure(422, "UNPROCESSABLE_ENTITY", detail(at+"/amount/breakdown/item_total", "body", "ITEM_TOTAL_MISMATCH",
			"Should equal sum of (unit_amount * quantity) across all items for a given purchase_unit."))
	}
	if taxed {
		if _, ok, _ := part("tax_total"); !ok {
			return failure(422, "UNPROCESSABLE_ENTITY", detail(at+"/items", "body", "TAX_TOTAL_REQUIRED",
				"If item details are specified (items.tax_total and items.quantity) corresponding amount.breakdown.tax_total is required."))
		}
		if taxSum != sums["tax_total"] {
			return failure(422, "UNPROCESSABLE_ENTITY", detail(at+"/amount/breakdown/tax_total", "body", "TAX_TOTAL_MISMATCH",
				"Should equal sum of (tax * quantity) across all items for a given purchase_unit."))
		}
	}
	return nil
}

func (f *Fake) order(id string) (object, *apiError) {
	o, ok := f.data.Orders[id]
	if !ok {
		return nil, notFound()
	}
	return o, nil
}

func (f *Fake) getOrder(id string) (object, *apiError) {
	o, err := f.order(id)
	if err != nil {
		return nil, err
	}
	return f.renderOrder(o), nil
}

func (f *Fake) approveURL(id string) string { return f.baseURL() + "/checkoutnow?token=" + id }

func (f *Fake) orderLinks(o object) []any {
	self := f.apiHost() + "/v2/checkout/orders/" + o["id"].(string)
	links := []any{link(self, "self", "GET")}
	switch o["status"] {
	case "CREATED", "PAYER_ACTION_REQUIRED":
		links = append(links, link(f.approveURL(o["id"].(string)), o[hidden+"action"].(string), "GET"))
	}
	switch o["status"] {
	case "CREATED", "PAYER_ACTION_REQUIRED", "APPROVED":
		action := "capture"
		if o["intent"] == "AUTHORIZE" {
			action = "authorize"
		}
		links = append(links, link(self, "update", "PATCH"), link(self+"/"+action, action, "POST"))
	}
	return links
}

func (f *Fake) renderOrder(o object) object {
	out := visible(o)
	units := make([]any, 0)
	for _, u := range list(o["purchase_units"]) {
		unit := visible(obj(u))
		if p := f.unitPayments(obj(u)); p != nil {
			unit["payments"] = p
		}
		units = append(units, unit)
	}
	out["purchase_units"] = units
	out["links"] = f.orderLinks(o)
	return out
}

func (f *Fake) unitPayments(unit object) object {
	p := object{}
	var refunds []any
	for _, id := range strs(unit[hidden+"captures"]) {
		c := f.data.Captures[id]
		p["captures"] = append(list(p["captures"]), f.renderCapture(c))
		for _, rid := range strs(c[hidden+"refunds"]) {
			refunds = append(refunds, f.renderRefund(f.data.Refunds[rid]))
		}
	}
	for _, id := range strs(unit[hidden+"authorizations"]) {
		p["authorizations"] = append(list(p["authorizations"]), f.renderAuthorization(f.data.Authorizations[id]))
	}
	if refunds != nil {
		p["refunds"] = refunds
	}
	if len(p) == 0 {
		return nil
	}
	return p
}

func strs(v any) []string {
	var out []string
	for _, x := range list(v) {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

var patchPath = regexp.MustCompile(`^/purchase_units/@reference_id=='([^']*)'/(.+)$`)

var (
	patchable    = map[string]bool{"amount": true, "description": true, "custom_id": true, "invoice_id": true, "soft_descriptor": true, "items": true, "shipping/name": true, "shipping/address": true, "shipping/type": true}
	notPatchable = map[string]bool{"/id": true, "/status": true, "/create_time": true, "/update_time": true, "/links": true}
)

func (f *Fake) patchOrder(id string, body any) *apiError {
	o, err := f.order(id)
	if err != nil {
		return err
	}
	ops, ok := body.([]any)
	if !ok || len(ops) == 0 {
		return badRequest("", "INVALID_PARAMETER_SYNTAX", "The value of a field does not conform to the expected format.")
	}
	switch o["status"] {
	case "CREATED", "PAYER_ACTION_REQUIRED", "APPROVED":
	default:
		return unprocessable("ORDER_COMPLETED_OR_VOIDED", "Order is voided or completed and hence cannot be patched.")
	}
	next := copyValue(o).(object)
	touched := map[int]bool{}
	for i, op := range ops {
		at := fmt.Sprintf("/%d", i)
		p := obj(op)
		if err := check(p, spec{"op": nil, "path": nil, "value": anyValue{}, "from": nil}, at); err != nil {
			return err
		}
		verb, path := str(p, "op"), str(p, "path")
		if verb == "" {
			return missingField(at + "/op")
		}
		if path == "" {
			return missingField(at + "/path")
		}
		if verb != "add" && verb != "replace" && verb != "remove" {
			return unsupported(at+"/op", "the patch operation "+verb+" (add, replace, remove)")
		}
		if notPatchable[path] {
			return failure(422, "UNPROCESSABLE_ENTITY", detail(path, "body", "FIELD_NOT_PATCHABLE", "Field cannot be patched."))
		}
		if path == "/intent" {
			v, _ := p["value"].(string)
			if verb != "replace" || (v != "CAPTURE" && v != "AUTHORIZE") {
				return invalidValue(at+"/value", p["value"])
			}
			next["intent"] = v
			continue
		}
		m := patchPath.FindStringSubmatch(path)
		if m == nil || !patchable[m[2]] {
			return unsupported(at+"/path", "patching "+path)
		}
		index := -1
		for j, u := range list(next["purchase_units"]) {
			if str(obj(u), "reference_id") == m[1] {
				index = j
			}
		}
		if index < 0 {
			return failure(422, "UNPROCESSABLE_ENTITY", detail(path, "body", "INVALID_PARAMETER_VALUE",
				fmt.Sprintf("No purchase unit has reference_id '%s'.", m[1])))
		}
		unit := obj(list(next["purchase_units"])[index])
		target, key := unit, m[2]
		if parent, child, ok := strings.Cut(m[2], "/"); ok {
			if unit[parent] == nil {
				unit[parent] = object{}
			}
			target, key = obj(unit[parent]), child
		}
		if verb == "remove" {
			if key == "amount" {
				return failure(422, "UNPROCESSABLE_ENTITY", detail(path, "body", "FIELD_NOT_PATCHABLE", "Field cannot be patched."))
			}
			delete(target, key)
		} else {
			if _, ok := p["value"]; !ok {
				return missingField(at + "/value")
			}
			target[key] = copyValue(p["value"])
		}
		touched[index] = true
	}
	for index := range touched {
		unit := obj(list(next["purchase_units"])[index])
		at := fmt.Sprintf("/purchase_units/%d", index)
		if err := check(visible(unit), unitSpec, at); err != nil {
			return err
		}
		if err := checkUnit(unit, at); err != nil {
			return err
		}
	}
	next["update_time"] = f.now()
	f.data.Orders[id] = next
	return nil
}

func (f *Fake) completeOrder(id, kind string, body any, full bool) (object, *apiError) {
	if err := check(body, spec{"payment_source": spec{}}, ""); err != nil {
		return nil, err
	}
	o, err := f.order(id)
	if err != nil {
		return nil, err
	}
	if o["intent"] != kind {
		other := strings.ToLower(o["intent"].(string))
		return nil, unprocessable("ACTION_DOES_NOT_MATCH_INTENT", fmt.Sprintf(
			"Order was created with an intent to '%s'. Please use v2/checkout/orders/order_id:%s to complete the transaction or alternately Create an order with an intent of '%s'.",
			o["intent"], other, kind))
	}
	switch o["status"] {
	case "APPROVED":
	case "COMPLETED":
		if kind == "CAPTURE" {
			return nil, unprocessable("ORDER_ALREADY_CAPTURED", "Order already captured.If 'intent=CAPTURE' only one capture per order is allowed.")
		}
		return nil, unprocessable("ORDER_ALREADY_AUTHORIZED", "Order already authorized.If 'intent=AUTHORIZE' only one authorization per order is allowed.")
	default:
		return nil, unprocessable("ORDER_NOT_APPROVED", "Payer has not yet approved the Order for payment. Please redirect the payer to the 'rel':'approve' url returned as part of the HATEOAS links within the Create Order call or provide a valid payment_source in the request.")
	}
	if o[hidden+"funding"] == "declined" {
		e := unprocessable("INSTRUMENT_DECLINED", "The instrument presented  was either declined by the processor or bank, or it can't be used for this payment.")
		e.body["links"] = append(e.body["links"].([]any), link(f.approveURL(id), "redirect", "GET"))
		return nil, e
	}
	units := list(o["purchase_units"])
	if kind == "CAPTURE" {
		for _, u := range units {
			if inv := str(obj(u), "invoice_id"); inv != "" && f.invoiceUsed(inv) {
				return nil, unprocessable("DUPLICATE_INVOICE_ID", "Duplicate Invoice ID detected. To avoid a potential duplicate transaction your account setting requires that Invoice Id be unique for each transaction.")
			}
		}
	}
	type event struct {
		typ string
		obj object
	}
	var events []event
	for _, u := range units {
		unit := obj(u)
		cur, n, _ := amount(obj(unit["amount"]), "")
		if kind == "CAPTURE" {
			c := f.newCapture(o, unit, cur, n, "")
			unit[hidden+"captures"] = append(list(unit[hidden+"captures"]), c["id"])
			typ := "PAYMENT.CAPTURE.COMPLETED"
			if c["status"] == "DECLINED" {
				typ = "PAYMENT.CAPTURE.DENIED"
			}
			events = append(events, event{typ, c})
		} else {
			a := f.newAuthorization(o, unit, cur, n)
			unit[hidden+"authorizations"] = append(list(unit[hidden+"authorizations"]), a["id"])
			events = append(events, event{"PAYMENT.AUTHORIZATION.CREATED", a})
		}
	}
	o["status"] = "COMPLETED"
	o["update_time"] = f.now()
	for _, e := range events {
		f.emitPayment(e.typ, e.obj)
	}
	out := f.renderOrder(o)
	if full {
		return out, nil
	}
	min := object{"id": out["id"], "status": out["status"], "links": out["links"]}
	for _, k := range []string{"payment_source", "payer"} {
		if out[k] != nil {
			min[k] = out[k]
		}
	}
	var mu []any
	for _, u := range list(out["purchase_units"]) {
		unit := obj(u)
		m := object{"reference_id": unit["reference_id"], "payments": unit["payments"]}
		if unit["shipping"] != nil {
			m["shipping"] = unit["shipping"]
		}
		mu = append(mu, m)
	}
	min["purchase_units"] = mu
	return min, nil
}

func (f *Fake) invoiceUsed(invoice string) bool {
	for _, c := range f.data.Captures {
		if str(c, "invoice_id") == invoice && c["status"] != "DECLINED" {
			return true
		}
	}
	return false
}
