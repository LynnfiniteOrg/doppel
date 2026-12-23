package stripe

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func merge(specs ...spec) spec {
	out := spec{}
	for _, s := range specs {
		for k, v := range s {
			out[k] = v
		}
	}
	return out
}

var retrieveParams = spec{}

func (f *Fake) routeBilling(method string, parts []string, p map[string]any) (obj object, err *apiError, ok bool) {
	resource, rest := parts[0], parts[1:]
	if (resource == "checkout" || resource == "billing_portal") && len(rest) > 0 {
		resource, rest = resource+"/"+rest[0], rest[1:]
	}
	route := method + " " + resource
	switch {
	case len(rest) == 0 && method == "GET":
		lister, found := listers[resource]
		if !found {
			return nil, nil, false
		}
		obj, err = lister(f, p)
	case len(rest) == 0 && method == "POST":
		switch route {
		case "POST products":
			obj, err = f.createProduct(p)
		case "POST prices":
			obj, err = f.createPrice(p)
		case "POST checkout/sessions":
			obj, err = f.createSession(p)
		case "POST subscriptions":
			obj, err = f.createSubscription(p)
		case "POST billing_portal/configurations":
			obj, err = f.createPortalConfig(p)
		case "POST billing_portal/sessions":
			obj, err = f.createPortalSession(p)
		default:
			return nil, nil, false
		}
	case len(rest) == 1 && method == "GET":
		kind, found := retrievable[resource]
		if !found {
			return nil, nil, false
		}
		if err = check(p, retrieveParams); err == nil {
			obj, err = f.getKind(kind, rest[0])
		}
	case len(rest) == 1 && method == "POST":
		switch route {
		case "POST customers":
			obj, err = f.updateCustomer(rest[0], p)
		case "POST products":
			obj, err = f.updateProduct(rest[0], p)
		case "POST prices":
			obj, err = f.updatePrice(rest[0], p)
		case "POST subscriptions":
			obj, err = f.updateSubscription(rest[0], p)
		default:
			return nil, nil, false
		}
	case len(rest) == 1 && method == "DELETE" && resource == "subscriptions":
		obj, err = f.cancelSubscription(rest[0], p)
	case len(rest) == 2 && method == "GET" && resource == "checkout/sessions" && rest[1] == "line_items":
		obj, err = f.listLineItems(rest[0], p)
	case len(rest) == 2 && method == "POST" && resource == "checkout/sessions" && rest[1] == "expire":
		obj, err = f.expireSession(rest[0], p)
	default:
		return nil, nil, false
	}
	return obj, err, true
}

var retrievable = map[string]string{
	"products": "product", "prices": "price", "checkout/sessions": "checkout.session",
	"subscriptions": "subscription", "invoices": "invoice", "payment_methods": "payment_method",
	"billing_portal/configurations": "billing_portal.configuration",
}

func (f *Fake) getKind(kind, id string) (object, *apiError) {
	obj, ok := f.data.Objects[id]
	if !ok || obj["object"] != kind || !f.visible(obj) {
		if _, known := testCards[id]; known && kind == "payment_method" {
			return f.testPaymentMethod(id, nil), nil
		}
		return nil, missing(kind, id)
	}
	return obj, nil
}

func (f *Fake) ref(kind, id, param string) (object, *apiError) {
	obj, err := f.getKind(kind, id)
	if err != nil {
		return nil, fail(400, "invalid_request_error", "resource_missing", param, fmt.Sprintf("No such %s: '%s'", kind, id))
	}
	return obj, nil
}

type filter func(object) bool

func eq(field, want string) filter {
	return func(o object) bool { s, _ := o[field].(string); return s == want }
}

func (f *Fake) listOf(url, prefix, kind string, p map[string]any, s spec, filters map[string]func(string) filter) (object, *apiError) {
	if err := check(p, merge(listParams, s)); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(filters))
	for k := range filters {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var fs []filter
	for _, k := range keys {
		if v, ok := p[k].(string); ok && v != "" {
			fs = append(fs, filters[k](v))
		}
	}
	var items []object
	for _, o := range f.ofKind(prefix, kind) {
		keep := true
		for _, fl := range fs {
			keep = keep && fl(o)
		}
		if keep {
			items = append(items, o)
		}
	}
	return list(url, items, p)
}

func activeFilter(v string) filter {
	return func(o object) bool { return fmt.Sprint(o["active"]) == v }
}

func asFilter(field string) func(string) filter { return func(v string) filter { return eq(field, v) } }

var listers = map[string]func(*Fake, map[string]any) (object, *apiError){
	"customers": (*Fake).listCustomers,
	"payment_intents": func(f *Fake, p map[string]any) (object, *apiError) {
		return f.listOf("/v1/payment_intents", "pi", "payment_intent", p, spec{"customer": nil}, map[string]func(string) filter{"customer": asFilter("customer")})
	},
	"charges": func(f *Fake, p map[string]any) (object, *apiError) {
		return f.listOf("/v1/charges", "ch", "charge", p, spec{"customer": nil, "payment_intent": nil},
			map[string]func(string) filter{"customer": asFilter("customer"), "payment_intent": asFilter("payment_intent")})
	},
	"refunds": func(f *Fake, p map[string]any) (object, *apiError) {
		return f.listOf("/v1/refunds", "re", "refund", p, spec{"charge": nil, "payment_intent": nil},
			map[string]func(string) filter{"charge": asFilter("charge"), "payment_intent": asFilter("payment_intent")})
	},
	"products": func(f *Fake, p map[string]any) (object, *apiError) {
		if err := check(p, merge(listParams, spec{"active": nil, "ids": free})); err != nil {
			return nil, err
		}
		var items []object
		ids := strings_(p["ids"])
		for _, o := range f.products() {
			if v, ok := p["active"].(string); ok && fmt.Sprint(o["active"]) != v {
				continue
			}
			if len(ids) > 0 && !contains(ids, o["id"].(string)) {
				continue
			}
			items = append(items, o)
		}
		return list("/v1/products", items, p)
	},
	"prices": func(f *Fake, p map[string]any) (object, *apiError) {
		if err := check(p, merge(listParams, spec{"active": nil, "currency": nil, "product": nil, "type": nil,
			"lookup_keys": free, "recurring": spec{"interval": nil, "usage_type": nil}})); err != nil {
			return nil, err
		}
		keys := strings_(p["lookup_keys"])
		rec, _ := p["recurring"].(map[string]any)
		var items []object
		for _, o := range f.ofKind("price", "price") {
			switch {
			case p["active"] != nil && fmt.Sprint(o["active"]) != p["active"],
				p["currency"] != nil && o["currency"] != p["currency"],
				p["product"] != nil && o["product"] != p["product"],
				p["type"] != nil && o["type"] != p["type"],
				len(keys) > 0 && !contains(keys, fmt.Sprint(o["lookup_key"])):
				continue
			}
			if rec != nil {
				r, _ := o["recurring"].(map[string]any)
				if r == nil || (rec["interval"] != nil && r["interval"] != rec["interval"]) ||
					(rec["usage_type"] != nil && r["usage_type"] != rec["usage_type"]) {
					continue
				}
			}
			items = append(items, o)
		}
		return list("/v1/prices", items, p)
	},
	"checkout/sessions": func(f *Fake, p map[string]any) (object, *apiError) {
		return f.listOf("/v1/checkout/sessions", "cs", "checkout.session", p,
			spec{"customer": nil, "payment_intent": nil, "subscription": nil, "status": nil},
			map[string]func(string) filter{"customer": asFilter("customer"), "payment_intent": asFilter("payment_intent"),
				"subscription": asFilter("subscription"), "status": asFilter("status")})
	},
	"subscriptions": func(f *Fake, p map[string]any) (object, *apiError) {
		if err := check(p, merge(listParams, spec{"customer": nil, "price": nil, "status": nil})); err != nil {
			return nil, err
		}
		status := str(p, "status")
		if _, err := oneOf(p, "status", "active", "all", "canceled", "ended", "incomplete", "incomplete_expired",
			"past_due", "paused", "trialing", "unpaid"); err != nil {
			return nil, err
		}
		var items []object
		for _, o := range f.ofKind("sub", "subscription") {
			s := o["status"]
			switch {
			case p["customer"] != nil && o["customer"] != p["customer"],
				p["price"] != nil && !f.subscriptionHasPrice(o, str(p, "price")),
				status == "" && (s == "canceled" || s == "incomplete_expired"),
				status == "ended" && s != "canceled" && s != "incomplete_expired",
				status != "" && status != "all" && status != "ended" && s != status:
				continue
			}
			items = append(items, o)
		}
		return list("/v1/subscriptions", items, p)
	},
	"invoices": func(f *Fake, p map[string]any) (object, *apiError) {
		return f.listOf("/v1/invoices", "in", "invoice", p, spec{"customer": nil, "subscription": nil, "status": nil},
			map[string]func(string) filter{"customer": asFilter("customer"), "subscription": asFilter("subscription"), "status": asFilter("status")})
	},
	"billing_portal/configurations": func(f *Fake, p map[string]any) (object, *apiError) {
		return f.listOf("/v1/billing_portal/configurations", "bpc", "billing_portal.configuration", p,
			spec{"active": nil, "is_default": nil},
			map[string]func(string) filter{"active": activeFilter, "is_default": func(v string) filter {
				return func(o object) bool { return fmt.Sprint(o["is_default"]) == v }
			}})
	},
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func (f *Fake) updateCustomer(id string, p map[string]any) (object, *apiError) {
	c, err := f.get("cus", "customer", id)
	if err != nil {
		return nil, err
	}
	if err := check(p, spec{"email": nil, "name": nil, "description": nil, "phone": nil, "metadata": free,
		"invoice_settings": spec{"default_payment_method": nil}}); err != nil {
		return nil, err
	}
	for _, k := range []string{"email", "name", "description", "phone"} {
		if v, ok := p[k].(string); ok {
			if k == "email" && v != str(c, k) {
				f.customersByEmail = nil
			}
			c[k] = nullable(v)
		}
	}
	if is, ok := p["invoice_settings"].(map[string]any); ok {
		pm := str(is, "default_payment_method")
		if pm != "" {
			pmObj, err := f.paymentMethod(pm, id, "invoice_settings[default_payment_method]")
			if err != nil {
				return nil, err
			}
			pm = pmObj["id"].(string)
		}
		c["invoice_settings"] = object{"default_payment_method": nullable(pm), "custom_fields": nil, "footer": nil, "rendering_options": nil}
	}
	mergeMetadata(c, p)
	return c, nil
}

func (f *Fake) testPaymentMethod(token string, customer any) object {
	card, ok := testCards[token]
	if !ok {
		card = testCards["pm_card_visa_chargeDeclined"]
	}
	return object{
		"id": token, "object": "payment_method", "type": "card", "created": f.now(), "livemode": false,
		"customer": customer, "metadata": object{}, "allow_redisplay": "unspecified",
		"billing_details": object{"address": nil, "email": nil, "name": nil, "phone": nil},
		"card": object{"brand": card.brand, "last4": card.last4, "exp_month": int64(12), "exp_year": int64(f.clock().UTC().Year() + 3),
			"funding": card.funding, "country": card.country, "fingerprint": "doppel" + card.last4, "wallet": nil},
	}
}

func (f *Fake) paymentMethod(pm, customer, param string) (object, *apiError) {
	if obj, ok := f.data.Objects[pm]; ok && obj["object"] == "payment_method" {
		return obj, nil
	}
	card, known := testCards[pm]
	if !known {
		return nil, unknownPaymentMethod(pm, param)
	}
	if card.declines() && !card.attachable {
		failure := card.failure()
		failure["param"] = param
		return nil, &apiError{status: 402, body: object{"error": failure}}
	}
	obj := f.testPaymentMethod(pm, nullable(customer))
	obj["id"] = f.newID("pm")
	obj[cardToken] = pm
	f.data.Objects[obj["id"].(string)] = obj
	return obj, nil
}

const productOrder = "_doppel_product_order"

func (f *Fake) products() []object {
	var out []object
	for _, o := range f.data.Objects {
		if o["object"] == "product" && f.visible(o) {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool { return jsonInt(out[i][hidden+"n"]) > jsonInt(out[j][hidden+"n"]) })
	return out
}

var recurringSpec = spec{"interval": nil, "interval_count": nil, "trial_period_days": nil, "usage_type": nil}

var priceDataSpec = spec{"currency": nil, "unit_amount": nil, "unit_amount_decimal": nil, "product": nil,
	"product_data": spec{"name": nil, "description": nil, "images": free, "metadata": free, "tax_code": nil, "unit_label": nil, "statement_descriptor": nil},
	"recurring":    spec{"interval": nil, "interval_count": nil}, "tax_behavior": nil}

var productSpec = spec{"name": nil, "description": nil, "active": nil, "metadata": free, "id": nil,
	"default_price_data": spec{"currency": nil, "unit_amount": nil, "unit_amount_decimal": nil, "metadata": free,
		"recurring": spec{"interval": nil, "interval_count": nil}, "tax_behavior": nil},
	"images": free, "marketing_features": free, "unit_label": nil, "statement_descriptor": nil, "tax_code": nil,
	"url": nil, "shippable": nil}

func (f *Fake) createProduct(p map[string]any) (object, *apiError) {
	if err := check(p, productSpec); err != nil {
		return nil, err
	}
	return f.newProduct(p)
}

func (f *Fake) newProduct(p map[string]any) (object, *apiError) {
	name := str(p, "name")
	if name == "" {
		return nil, invalid("name", "Missing required param: name.")
	}
	active, set, err := boolParam(p, "active")
	if err != nil {
		return nil, err
	}
	if !set {
		active = true
	}
	id := str(p, "id")
	if id != "" {
		if _, exists := f.data.Objects[id]; exists {
			return nil, fail(400, "invalid_request_error", "resource_already_exists", "id", "Product already exists.")
		}
	} else {
		id = f.newID("prod")
	}
	f.data.Counters[productOrder]++
	features := []any{}
	for _, mf := range listParam(p["marketing_features"]) {
		if m, ok := mf.(map[string]any); ok {
			features = append(features, object{"name": m["name"]})
		}
	}
	prod := object{
		"id": id, "object": "product", "active": active, "name": name, "description": nullable(str(p, "description")),
		"metadata": metadata(p), "default_price": nil, "images": orEmpty(listParam(p["images"])),
		"marketing_features": features, "created": f.now(), "updated": f.now(), "livemode": false,
		"type": "service", "unit_label": nullable(str(p, "unit_label")), "url": nullable(str(p, "url")),
		"statement_descriptor": nullable(str(p, "statement_descriptor")), "tax_code": nullable(str(p, "tax_code")),
		"shippable": nil, "package_dimensions": nil, "attributes": []any{},
		hidden + "n": int64(f.data.Counters[productOrder]),
	}
	if dp, ok := p["default_price_data"].(map[string]any); ok {
		price, err := f.newPrice(dp, id, "default_price_data")
		if err != nil {
			return nil, err
		}
		prod["default_price"] = price["id"]
	}
	f.data.Objects[id] = prod
	return prod, nil
}

func orEmpty(v []any) []any {
	if v == nil {
		return []any{}
	}
	return v
}

func (f *Fake) updateProduct(id string, p map[string]any) (object, *apiError) {
	prod, err := f.getKind("product", id)
	if err != nil {
		return nil, err
	}
	if err := check(p, spec{"name": nil, "description": nil, "active": nil, "metadata": free, "default_price": nil,
		"images": free, "marketing_features": free, "unit_label": nil, "statement_descriptor": nil, "tax_code": nil, "url": nil}); err != nil {
		return nil, err
	}
	active, set, err := boolParam(p, "active")
	if err != nil {
		return nil, err
	}
	if dp, ok := p["default_price"].(string); ok && dp != "" {
		price, err := f.ref("price", dp, "default_price")
		if err != nil {
			return nil, err
		}
		if price["product"] != id {
			return nil, fail(400, "invalid_request_error", "", "default_price",
				fmt.Sprintf("The price %s does not belong to product %s.", dp, id))
		}
	}
	if set {
		prod["active"] = active
	}
	if v, ok := p["name"].(string); ok {
		if v == "" {
			return nil, invalid("name", "You cannot unset name.")
		}
		prod["name"] = v
	}
	for _, k := range []string{"description", "unit_label", "statement_descriptor", "tax_code", "url", "default_price"} {
		if v, ok := p[k].(string); ok {
			prod[k] = nullable(v)
		}
	}
	if _, ok := p["images"]; ok {
		prod["images"] = orEmpty(listParam(p["images"]))
	}
	mergeMetadata(prod, p)
	prod["updated"] = f.now()
	return prod, nil
}

var priceSpec = spec{"currency": nil, "unit_amount": nil, "unit_amount_decimal": nil, "product": nil,
	"product_data": spec{"name": nil, "active": nil, "metadata": free, "statement_descriptor": nil, "tax_code": nil, "unit_label": nil, "id": nil},
	"recurring":    recurringSpec, "lookup_key": nil, "transfer_lookup_key": nil, "nickname": nil, "metadata": free,
	"active": nil, "tax_behavior": nil, "billing_scheme": nil}

func (f *Fake) createPrice(p map[string]any) (object, *apiError) {
	if err := check(p, priceSpec); err != nil {
		return nil, err
	}
	return f.newPrice(p, "", "")
}

func (f *Fake) newPrice(p map[string]any, product, prefix string) (object, *apiError) {
	name := func(k string) string {
		if prefix == "" {
			return k
		}
		return prefix + "[" + k + "]"
	}
	currency := strings.ToLower(str(p, "currency"))
	if currency == "" {
		return nil, invalid(name("currency"), "Missing required param: "+name("currency")+".")
	}
	if s, err := oneOf(p, "billing_scheme", "per_unit", "tiered"); err != nil {
		return nil, err
	} else if s == "tiered" {
		return nil, unsupportedValue(name("billing_scheme"), s)
	}
	amount, ok, err := intParam(p, "unit_amount")
	if err != nil {
		return nil, err
	}
	if !ok {
		if d := str(p, "unit_amount_decimal"); d != "" {
			n, isInt := integer(d)
			if !isInt {
				return nil, unsupportedValue(name("unit_amount_decimal"), d)
			}
			amount, ok = n, true
		}
	}
	if !ok {
		return nil, invalid(name("unit_amount"), "Missing required param: "+name("unit_amount")+".")
	}
	if amount < 0 {
		return nil, fail(400, "invalid_request_error", "parameter_invalid_integer", name("unit_amount"), "This value must be greater than or equal to 0.")
	}
	var recurring any
	typ := "one_time"
	if r, ok := p["recurring"].(map[string]any); ok {
		interval, err := oneOf(r, "interval", "day", "week", "month", "year")
		if err != nil {
			return nil, err
		}
		if interval == "" {
			return nil, invalid(name("recurring[interval]"), "Missing required param: "+name("recurring[interval]")+".")
		}
		count, set, err := intParam(r, "interval_count")
		if err != nil {
			return nil, err
		}
		if !set {
			count = 1
		}
		var trial any
		if days, set, err := intParam(r, "trial_period_days"); err != nil {
			return nil, err
		} else if set {
			trial = days
		}
		usage, err := oneOf(r, "usage_type", "licensed", "metered")
		if err != nil {
			return nil, err
		}
		if usage == "metered" {
			return nil, unsupportedValue(name("recurring[usage_type]"), usage)
		}
		recurring = object{"interval": interval, "interval_count": count, "trial_period_days": trial,
			"usage_type": "licensed", "aggregate_usage": nil, "meter": nil}
		typ = "recurring"
	}
	active, set, err := boolParam(p, "active")
	if err != nil {
		return nil, err
	}
	if !set {
		active = true
	}
	if product == "" {
		product = str(p, "product")
		if product != "" {
			if _, err := f.ref("product", product, name("product")); err != nil {
				return nil, err
			}
		}
	}
	if pd, ok := p["product_data"].(map[string]any); ok {
		if product != "" {
			return nil, fail(400, "invalid_request_error", "", name("product_data"),
				"You may only specify one of these parameters: product, product_data.")
		}
		prod, err := f.newProduct(pd)
		if err != nil {
			return nil, err
		}
		product = prod["id"].(string)
	}
	if product == "" {
		return nil, invalid(name("product"), "Missing required param: "+name("product")+".")
	}
	lookup := str(p, "lookup_key")
	if lookup != "" {
		if owner := f.priceByLookupKey(lookup); owner != nil {
			if str(p, "transfer_lookup_key") != "true" {
				return nil, fail(400, "invalid_request_error", "lookup_key_already_exists", "lookup_key",
					fmt.Sprintf("A price (`%s`) already uses that lookup key.", owner["id"]))
			}
			owner["lookup_key"] = nil
		}
	}
	price := object{
		"id": f.newID("price"), "object": "price", "active": active, "billing_scheme": "per_unit",
		"created": f.now(), "currency": currency, "custom_unit_amount": nil, "livemode": false,
		"lookup_key": nullable(lookup), "metadata": metadata(p), "nickname": nullable(str(p, "nickname")),
		"product": product, "recurring": recurring, "tax_behavior": "unspecified", "tiers_mode": nil,
		"transform_quantity": nil, "type": typ, "unit_amount": amount, "unit_amount_decimal": fmt.Sprint(amount),
	}
	if tb, err := oneOf(p, "tax_behavior", "exclusive", "inclusive", "unspecified"); err != nil {
		return nil, err
	} else if tb != "" {
		price["tax_behavior"] = tb
	}
	f.data.Objects[price["id"].(string)] = price
	return price, nil
}

func (f *Fake) priceByLookupKey(key string) object {
	for _, o := range f.ofKind("price", "price") {
		if o["lookup_key"] == key {
			return o
		}
	}
	return nil
}

func (f *Fake) updatePrice(id string, p map[string]any) (object, *apiError) {
	price, err := f.getKind("price", id)
	if err != nil {
		return nil, err
	}
	if err := check(p, spec{"active": nil, "nickname": nil, "metadata": free, "lookup_key": nil,
		"transfer_lookup_key": nil, "tax_behavior": nil}); err != nil {
		return nil, err
	}
	active, set, err := boolParam(p, "active")
	if err != nil {
		return nil, err
	}
	if key, ok := p["lookup_key"].(string); ok && key != "" && price["lookup_key"] != key {
		if owner := f.priceByLookupKey(key); owner != nil {
			if str(p, "transfer_lookup_key") != "true" {
				return nil, fail(400, "invalid_request_error", "lookup_key_already_exists", "lookup_key",
					fmt.Sprintf("A price (`%s`) already uses that lookup key.", owner["id"]))
			}
			owner["lookup_key"] = nil
		}
	}
	if set {
		price["active"] = active
	}
	for _, k := range []string{"nickname", "lookup_key", "tax_behavior"} {
		if v, ok := p[k].(string); ok {
			price[k] = nullable(v)
		}
	}
	mergeMetadata(price, p)
	return price, nil
}

var lineItemSpec = spec{"price": nil, "quantity": nil, "price_data": priceDataSpec}

var sessionSpec = merge(checkoutExtraSpec, spec{"mode": nil, "line_items": []spec{lineItemSpec}, "success_url": nil, "cancel_url": nil,
	"customer": nil, "customer_email": nil, "customer_creation": nil, "client_reference_id": nil, "metadata": free,
	"allow_promotion_codes": nil, "payment_method_types": free, "billing_address_collection": nil, "locale": nil,
	"expires_at": nil, "submit_type": nil, "ui_mode": nil,
	"subscription_data":   subscriptionDataSpec,
	"payment_intent_data": merge(intentConnectSpec, spec{"metadata": free, "description": nil, "receipt_email": nil, "statement_descriptor": nil})})

func (f *Fake) createSession(p map[string]any) (object, *apiError) {
	if err := check(p, sessionSpec); err != nil {
		return nil, err
	}
	mode, err := oneOf(p, "mode", "payment", "setup", "subscription")
	if err != nil {
		return nil, err
	}
	legacy := mapParam(p, "subscription_data")["items"] != nil
	if mode == "" && legacy {
		mode = "subscription"
	}
	if mode == "" {
		return nil, invalid("mode", "Missing required param: mode.")
	}
	if ui := str(p, "ui_mode"); ui != "" && ui != "hosted" {
		return nil, unsupportedValue("ui_mode", ui)
	}
	if str(p, "success_url") == "" {
		return nil, invalid("success_url", "Missing required param: success_url.")
	}
	customer, email := str(p, "customer"), str(p, "customer_email")
	if customer != "" && email != "" {
		return nil, fail(400, "invalid_request_error", "", "customer_email",
			"You may only specify one of these parameters: customer, customer_email.")
	}
	if customer != "" {
		if _, err := f.ref("customer", customer, "customer"); err != nil {
			return nil, err
		}
	}
	if mode == "setup" {
		return f.createSetupSession(p, customer, email)
	}
	if _, err := f.intentConnect(mapParam(p, "payment_intent_data"), "payment_intent_data", 0); err != nil {
		return nil, err
	}
	extras, err := f.checkoutExtras(p, mode, customer)
	if err != nil {
		return nil, err
	}
	creation, err := oneOf(p, "customer_creation", "always", "if_required")
	if err != nil {
		return nil, err
	}
	if creation != "" && mode != "payment" {
		return nil, fail(400, "invalid_request_error", "", "customer_creation",
			"`customer_creation` can only be used in `payment` mode.")
	}
	if creation == "" && mode == "payment" && customer == "" {
		creation = "if_required"
		if !f.since(v2022Aug) {
			creation = "always"
		}
	}
	if _, ok := p["subscription_data"]; ok && mode != "subscription" {
		return nil, fail(400, "invalid_request_error", "", "subscription_data", "You can not pass `subscription_data` in `payment` mode.")
	}
	if _, ok := p["payment_intent_data"]; ok && mode != "payment" {
		return nil, fail(400, "invalid_request_error", "", "payment_intent_data", "You can not pass `payment_intent_data` in `subscription` mode.")
	}
	var trial any
	if days, set, err := intParam(mapParam(p, "subscription_data"), "trial_period_days"); err != nil {
		return nil, err
	} else if set {
		if days < 1 || days > 730 {
			return nil, fail(400, "invalid_request_error", "parameter_invalid_integer", "subscription_data[trial_period_days]", "Trial period must be between 1 and 730 days.")
		}
		trial = days
	}
	billingMode, err := f.billingMode(mapParam(p, "subscription_data"), "subscription_data[billing_mode]")
	if err != nil {
		return nil, err
	}
	fromPlan, err := trialFromPlan(mapParam(p, "subscription_data"))
	if err != nil {
		return nil, err
	}
	raw := listParam(p["line_items"])
	itemPrefix, priceKey := "line_items[%d]", "price"
	if legacy {
		if len(raw) > 0 {
			return nil, fail(400, "invalid_request_error", "", "line_items",
				"You cannot combine `line_items` with `subscription_data[items]`.")
		}
		raw, itemPrefix, priceKey = legacyItems(mapParam(p, "subscription_data")), "subscription_data[items][%d]", "plan"
	}
	if len(raw) == 0 {
		return nil, invalid("line_items", "Missing required param: line_items.")
	}
	type want struct {
		price  object
		data   map[string]any
		qty    int64
		prefix string
	}
	var wants []want
	for i, item := range raw {
		m := item.(map[string]any)
		prefix := fmt.Sprintf(itemPrefix, i)
		qty, set, err := intParam(m, "quantity")
		if err != nil {
			return nil, err
		}
		if !set && legacy {
			qty, set = 1, true
		}
		if !set {
			return nil, invalid(prefix+"[quantity]", "Missing required param: "+prefix+"[quantity].")
		}
		if qty < 1 {
			return nil, fail(400, "invalid_request_error", "parameter_invalid_integer", prefix+"[quantity]", "This value must be greater than or equal to 1.")
		}
		w := want{qty: qty, prefix: prefix}
		param := prefix + "[" + priceKey + "]"
		switch id, data := str(m, priceKey), mapParam(m, "price_data"); {
		case id != "" && m["price_data"] != nil:
			return nil, fail(400, "invalid_request_error", "", param, "You may only specify one of these parameters: price, price_data.")
		case id != "":
			if w.price, err = f.ref("price", id, param); err != nil {
				if legacy {
					return nil, fail(400, "invalid_request_error", "resource_missing", param, fmt.Sprintf("No such plan: '%s'", id))
				}
				return nil, err
			}
			if w.price["active"] != true {
				return nil, fail(400, "invalid_request_error", "", param, fmt.Sprintf("The price specified is inactive. This field only accepts active prices."))
			}
		case legacy:
			return nil, invalid(param, "Missing required param: "+param+".")
		case data != nil:
			w.data = data
		default:
			return nil, invalid(param, "You must specify either `price` or `price_data` in "+prefix+".")
		}
		wants = append(wants, w)
	}
	var items []any
	var currency string
	var total int64
	recurring := false
	for _, w := range wants {
		price := w.price
		if price == nil {
			if price, err = f.newPrice(w.data, "", w.prefix+"[price_data]"); err != nil {
				return nil, err
			}
			price["active"] = false
		}
		if price["type"] == "recurring" {
			recurring = true
		}
		c := price["currency"].(string)
		if currency != "" && c != currency {
			return nil, fail(400, "invalid_request_error", "", w.prefix, "All prices must use the same currency.")
		}
		currency = c
		amount := jsonInt(price["unit_amount"]) * w.qty
		total += amount
		items = append(items, object{"id": f.newID("li"), "price": price["id"], "quantity": w.qty, "amount": amount})
	}
	if mode == "subscription" && !recurring {
		return nil, fail(400, "invalid_request_error", "", "line_items",
			"You must provide at least one recurring price in `subscription` mode when using prices.")
	}
	if mode == "payment" && recurring {
		return nil, fail(400, "invalid_request_error", "", "line_items",
			"You specified `payment` mode but passed a recurring price. Either switch to `subscription` mode or use only one-time prices.")
	}
	promo, _, err := boolParam(p, "allow_promotion_codes")
	if err != nil {
		return nil, err
	}
	s := object{
		"id": f.newID("cs"), "object": "checkout.session", "mode": mode, "status": "open", "payment_status": "unpaid",
		"amount_subtotal": total, "amount_total": total, "currency": currency, "created": f.now(),
		"expires_at": f.now() + 24*60*60, "livemode": false, "customer": nullable(customer),
		"customer_email": nullable(email), "customer_creation": nullable(creation), "customer_details": nil,
		"client_reference_id": nullable(str(p, "client_reference_id")), "metadata": metadata(p),
		"success_url": str(p, "success_url"), "cancel_url": nullable(str(p, "cancel_url")),
		"payment_intent": nil, "subscription": nil, "invoice": nil, "payment_method_types": []any{"card"},
		"allow_promotion_codes": nullOr(promo, p["allow_promotion_codes"] != nil), "locale": nullable(str(p, "locale")),
		"billing_address_collection": nullable(str(p, "billing_address_collection")), "ui_mode": "hosted",
		"submit_type": nullable(str(p, "submit_type")), "after_expiration": nil, "url": nil,
		"total_details":                object{"amount_discount": int64(0), "amount_shipping": int64(0), "amount_tax": int64(0)},
		hidden + "line_items":          items,
		hidden + "trial_period_days":   trial,
		hidden + "subscription_data":   mapParam(p, "subscription_data"),
		hidden + "payment_intent_data": mapParam(p, "payment_intent_data"),
		hidden + "trial_from_plan":     fromPlan,
	}
	if mode == "subscription" {
		s[billingModeKey] = billingMode
	}
	if mode == "payment" && f.since(v2023Aug) {
		s["payment_method_collection"] = "if_required"
	}
	if err := f.applyCheckoutExtras(s, extras); err != nil {
		return nil, err
	}
	if mode == "payment" && jsonInt(s["amount_total"]) > 0 && !f.since(v2022Aug) {
		pi, err := f.sessionIntent(s, customer)
		if err != nil {
			return nil, err
		}
		s["payment_intent"] = pi["id"]
	}
	f.data.Objects[s["id"].(string)] = s
	return s, nil
}

func mapParam(p map[string]any, key string) map[string]any {
	m, _ := p[key].(map[string]any)
	return m
}

func nullOr(v bool, set bool) any {
	if !set {
		return nil
	}
	return v
}

func (f *Fake) lineItems(s object) ([]object, *apiError) {
	var out []object
	for _, item := range listParam(s[hidden+"line_items"]) {
		it := item.(map[string]any)
		price := f.data.Objects[it["price"].(string)]
		amount := jsonInt(it["amount"])
		discount := jsonInt(it[hidden+"discount"])
		desc := ""
		if prod, ok := f.data.Objects[fmt.Sprint(price["product"])]; ok {
			desc = fmt.Sprint(prod["name"])
		}
		out = append(out, object{
			"id": it["id"], "object": "item", "amount_discount": discount, "amount_subtotal": amount,
			"amount_tax": int64(0), "amount_total": amount - discount, "currency": price["currency"],
			"description": desc, "price": it["price"], "quantity": it["quantity"],
		})
	}
	return out, nil
}

func (f *Fake) listLineItems(id string, p map[string]any) (object, *apiError) {
	s, err := f.getKind("checkout.session", id)
	if err != nil {
		return nil, err
	}
	if err := check(p, listParams); err != nil {
		return nil, err
	}
	items, _ := f.lineItems(s)
	return list("/v1/checkout/sessions/"+id+"/line_items", items, p)
}

func (f *Fake) expireSession(id string, p map[string]any) (object, *apiError) {
	s, err := f.getKind("checkout.session", id)
	if err != nil {
		return nil, err
	}
	if err := check(p, spec{}); err != nil {
		return nil, err
	}
	if s["status"] != "open" {
		return nil, fail(400, "invalid_request_error", "", "",
			fmt.Sprintf(`Only Checkout Sessions with a status in ["open"] can be expired. This Checkout Session has a status of "%s".`, s["status"]))
	}
	s["status"] = "expired"
	if pi := f.data.Objects[str(s, "payment_intent")]; pi != nil {
		if _, err := f.cancelIntent(pi["id"].(string), nil); err != nil {
			return nil, err
		}
	}
	f.emit("checkout.session.expired", s)
	return s, nil
}

func (f *Fake) completeSession(s object, v visitor) *apiError {
	if err := checkVisitor(s, v); err != nil {
		return err
	}
	email := v.email
	customer, _ := s["customer"].(string)
	if email == "" {
		email, _ = s["customer_email"].(string)
	}
	if customer != "" && email == "" {
		email, _ = f.data.Objects[customer]["email"].(string)
	}
	if email == "" {
		email = "customer@example.com"
	}
	if customer == "" && (s["mode"] == "subscription" || s["customer_creation"] == "always" || invoiceCreation(s)) {
		c := f.createCustomer(map[string]any{"email": email})
		customer = c["id"].(string)
	}
	pm, err := f.paymentMethod("pm_card_visa", customer, "payment_method")
	if err != nil {
		return err
	}
	pm["billing_details"].(map[string]any)["email"] = email
	pmID := pm["id"].(string)
	s["customer"] = nullable(customer)
	s["customer_details"] = object{"email": email, "name": nil, "phone": nil, "address": nil, "tax_exempt": "none", "tax_ids": []any{}}
	f.collect(s, customer, v)
	var after func()
	switch s["mode"] {
	case "setup":
		after = f.completeSetup(s, pm)
	case "payment":
		if jsonInt(s["amount_total"]) == 0 {
			s["payment_status"] = "no_payment_required"
			after = f.invoicePayment(s, nil)
			break
		}
		pi, err := f.sessionIntent(s, customer)
		if err != nil {
			return err
		}
		if pi, err = f.confirmIntent(pi["id"].(string), map[string]any{"payment_method": pmID}); err != nil {
			return err
		}
		s["payment_intent"] = pi["id"]
		s["payment_status"] = "paid"
		after = f.invoicePayment(s, pi)
	case "subscription":
		var items []subItem
		for _, it := range listParam(s[hidden+"line_items"]) {
			m := it.(map[string]any)
			items = append(items, subItem{price: m["price"].(string), qty: jsonInt(m["quantity"])})
		}
		sd := mapParam(s, hidden+"subscription_data")
		trial, hasTrial := integer(s[hidden+"trial_period_days"])
		if !hasTrial && s[hidden+"trial_from_plan"] != false {
			for _, it := range items {
				if rec, ok := f.data.Objects[it.price]["recurring"].(map[string]any); ok {
					if days, ok := integer(rec["trial_period_days"]); ok {
						trial = days
					}
				}
			}
		}
		sub, inv, err := f.newSubscription(customer, items, subOptions{mode: str(s, billingModeKey), payFirst: f.since(basil), trialDays: trial, pm: pmID, defaultPM: pmID,
			metadata: metadataOrEmpty(sd), description: str(sd, "description"), coupon: mapParam(s, hidden+"coupon")})
		if err != nil {
			return err
		}
		s["subscription"] = sub["id"]
		s["invoice"] = inv["id"]
		s["payment_status"] = "paid"
		if jsonInt(inv["amount_due"]) == 0 {
			s["payment_status"] = "no_payment_required"
		}
	}
	s["status"] = "complete"
	f.emit("checkout.session.completed", s)
	if after != nil {
		after()
	}
	return nil
}

func metadataOrEmpty(p map[string]any) object {
	if p == nil {
		return object{}
	}
	return metadata(p)
}

type subItem struct {
	id       string
	price    string
	qty      int64
	metadata object
}

type subOptions struct {
	mode              string
	payFirst          bool
	coupon            object
	trialDays         int64
	pm, defaultPM     string
	metadata          object
	description       string
	cancelAtPeriodEnd bool
	offSession        bool
	mustPay           bool
}

func addInterval(t time.Time, interval string, count int64) time.Time {
	n := int(count)
	switch interval {
	case "day":
		return t.AddDate(0, 0, n)
	case "week":
		return t.AddDate(0, 0, 7*n)
	case "year":
		return t.AddDate(n, 0, 0)
	}
	return t.AddDate(0, n, 0)
}

var subscriptionSpec = spec{"customer": nil, "items": []spec{{"price": nil, "quantity": nil, "metadata": free}},
	"default_payment_method": nil, "trial_period_days": nil, "metadata": free, "cancel_at_period_end": nil,
	"payment_behavior": nil, "collection_method": nil, "description": nil, "off_session": nil,
	"proration_behavior": nil, "currency": nil, "coupon": nil, "discounts": subscriptionDiscountSpec, "billing_mode": billingModeSpec}

var subscriptionDiscountSpec = []spec{{"coupon": nil, "promotion_code": nil, "discount": nil}}

func (f *Fake) createSubscription(p map[string]any) (object, *apiError) {
	if err := check(p, subscriptionSpec); err != nil {
		return nil, err
	}
	customer := str(p, "customer")
	if customer == "" {
		return nil, invalid("customer", "Missing required param: customer.")
	}
	cus, err := f.ref("customer", customer, "customer")
	if err != nil {
		return nil, err
	}
	behavior, err := oneOf(p, "payment_behavior", "allow_incomplete", "default_incomplete", "error_if_incomplete", "pending_if_incomplete")
	if err != nil {
		return nil, err
	}
	if b := behavior; b == "default_incomplete" || b == "pending_if_incomplete" {
		return nil, unsupportedValue("payment_behavior", b)
	}
	if c, err := oneOf(p, "collection_method", "charge_automatically", "send_invoice"); err != nil {
		return nil, err
	} else if c == "send_invoice" {
		return nil, unsupportedValue("collection_method", c)
	}
	var items []subItem
	for i, raw := range listParam(p["items"]) {
		m := raw.(map[string]any)
		qty, set, err := intParam(m, "quantity")
		if err != nil {
			return nil, err
		}
		if !set {
			qty = 1
		}
		price := str(m, "price")
		if price == "" {
			return nil, invalid(fmt.Sprintf("items[%d][price]", i), fmt.Sprintf("Missing required param: items[%d][price].", i))
		}
		items = append(items, subItem{price: price, qty: qty, metadata: metadata(m)})
	}
	if len(items) == 0 {
		return nil, invalid("items", "Missing required param: items.")
	}
	if c := strings.ToLower(str(p, "currency")); c != "" {
		if price := f.data.Objects[items[0].price]; price != nil && price["currency"] != c {
			return nil, fail(400, "invalid_request_error", "", "currency",
				fmt.Sprintf("The currency `%s` does not match the currency of the prices (`%s`).", c, price["currency"]))
		}
	}
	trial, _, err := intParam(p, "trial_period_days")
	if err != nil {
		return nil, err
	}
	cape, _, err := boolParam(p, "cancel_at_period_end")
	if err != nil {
		return nil, err
	}
	mode, err := f.billingMode(p, "billing_mode")
	if err != nil {
		return nil, err
	}
	coupon, _, err := f.subscriptionCoupon(p)
	if err != nil {
		return nil, err
	}
	if price := f.data.Objects[items[0].price]; price != nil {
		if err := couponCurrency(coupon, price["currency"]); err != nil {
			return nil, err
		}
	}
	pm, defaultPM := "", str(p, "default_payment_method")
	if defaultPM == "" {
		if is, ok := cus["invoice_settings"].(map[string]any); ok {
			pm, _ = is["default_payment_method"].(string)
		}
	} else {
		obj, err := f.paymentMethod(defaultPM, customer, "default_payment_method")
		if err != nil {
			return nil, err
		}
		pm, defaultPM = obj["id"].(string), obj["id"].(string)
	}
	sub, _, err := f.newSubscription(customer, items, subOptions{mode: mode, coupon: coupon, trialDays: trial, pm: pm, defaultPM: defaultPM, metadata: metadata(p),
		description: str(p, "description"), cancelAtPeriodEnd: cape, offSession: offSession(p), mustPay: behavior == "error_if_incomplete"})
	return sub, err
}

func (f *Fake) newSubscription(customer string, items []subItem, o subOptions) (object, object, *apiError) {
	var currency, interval string
	var count, amount int64
	for i, it := range items {
		param := fmt.Sprintf("items[%d][price]", i)
		price, err := f.ref("price", it.price, param)
		if err != nil {
			return nil, nil, err
		}
		rec, ok := price["recurring"].(map[string]any)
		if !ok {
			return nil, nil, fail(400, "invalid_request_error", "", param,
				fmt.Sprintf("The price specified is set to `type=one_time` but this field only accepts prices with `type=recurring`."))
		}
		if price["active"] != true {
			return nil, nil, fail(400, "invalid_request_error", "", param, "The price specified is inactive. This field only accepts active prices.")
		}
		if i == 0 {
			currency, interval, count = price["currency"].(string), rec["interval"].(string), jsonInt(rec["interval_count"])
		} else if price["currency"] != currency || rec["interval"] != interval || jsonInt(rec["interval_count"]) != count {
			return nil, nil, fail(400, "invalid_request_error", "", param, "All prices on a subscription must have the same `currency` and `recurring.interval`.")
		}
		amount += jsonInt(price["unit_amount"]) * it.qty
	}
	due := amount - couponAmount(o.coupon, amount)
	if o.trialDays > 0 {
		due = 0
	}
	if due > 0 && o.pm == "" {
		return nil, nil, fail(400, "invalid_request_error", "resource_missing", "",
			"This customer has no attached payment source or default payment method. Please consider adding a default payment method.")
	}
	var unpaid *apiError
	if due > 0 {
		var err *apiError
		if unpaid, err = f.firstPayment(o.pm, o.offSession); err != nil {
			return nil, nil, err
		}
		if unpaid != nil && o.mustPay {
			return nil, nil, unpaid
		}
	}
	start := f.clock().UTC()
	end := addInterval(start, interval, count)
	status := "active"
	var trialStart, trialEnd any
	if o.trialDays > 0 {
		status = "trialing"
		end = start.AddDate(0, 0, int(o.trialDays))
		trialStart, trialEnd = start.Unix(), end.Unix()
	}
	id := f.newID("sub")
	var data []any
	for _, it := range items {
		data = append(data, f.newSubItem(id, it, start.Unix(), end.Unix()))
	}
	sub := object{
		"id": id, "object": "subscription", "status": status, "customer": customer, "currency": currency,
		"items":   object{"object": "list", "data": data, "has_more": false, "url": "/v1/subscription_items?subscription=" + id},
		"created": f.now(), "start_date": f.now(), "billing_cycle_anchor": end.Unix(),
		"current_period_start": start.Unix(), "current_period_end": end.Unix(),
		"trial_start": trialStart, "trial_end": trialEnd, "cancel_at_period_end": o.cancelAtPeriodEnd,
		"cancel_at": nil, "canceled_at": nil, "ended_at": nil, "latest_invoice": nil,
		"default_payment_method": nullable(o.defaultPM), "metadata": o.metadata, "description": nullable(o.description),
		"collection_method": "charge_automatically", "livemode": false, "discount": nil, "discounts": []any{},
		"pause_collection": nil, "schedule": nil, "days_until_due": nil, "default_source": nil,
		"cancellation_details": object{"comment": nil, "feedback": nil, "reason": nil},
		"trial_settings":       object{"end_behavior": object{"missing_payment_method": "create_invoice"}},
	}
	if o.trialDays == 0 {
		sub["billing_cycle_anchor"] = start.Unix()
	}
	if o.cancelAtPeriodEnd {
		sub["cancel_at"], sub["canceled_at"] = end.Unix(), f.now()
	}
	if o.mode != "" {
		sub[billingModeKey] = o.mode
	}
	f.data.Objects[id] = sub
	if o.coupon != nil {
		sub["discount"] = f.newDiscount(o.coupon, customer, id)
		sub["discounts"] = []any{sub["discount"].(object)["id"]}
	}
	inv := f.newInvoice(sub, due, start.Unix(), end.Unix())
	sub["latest_invoice"] = inv["id"]
	var pi object
	if due > 0 {
		created, err := f.createIntent(map[string]any{"amount": due, "currency": currency, "customer": customer,
			"description": "Subscription creation", "setup_future_usage": "off_session"})
		if err != nil {
			return nil, nil, err
		}
		pi = created
		if unpaid != nil {
			holdInvoice(sub, inv, pi, "incomplete")
		}
		inv["payment_intent"] = pi["id"]
	}
	if !o.payFirst || pi == nil {
		f.emit("customer.subscription.created", sub)
	}
	if pi != nil {
		_, err := f.confirmIntent(pi["id"].(string), map[string]any{"payment_method": o.pm, "off_session": o.offSession})
		if unpaid != nil {
			return sub, inv, nil
		}
		if err != nil {
			return nil, nil, err
		}
		inv["charge"] = f.data.Objects[pi["id"].(string)]["latest_charge"]
		if o.payFirst {
			f.emit("customer.subscription.created", sub)
		}
	}
	f.emit("invoice.paid", inv)
	f.emit("invoice.payment_succeeded", inv)
	return sub, inv, nil
}

func (f *Fake) newSubItem(sub string, it subItem, start, end int64) object {
	md := it.metadata
	if md == nil {
		md = object{}
	}
	return object{"id": f.newID("si"), "object": "subscription_item", "created": f.now(), "metadata": md,
		"price": it.price, "quantity": it.qty, "subscription": sub, "discounts": []any{}, "tax_rates": []any{},
		"current_period_start": start, "current_period_end": end}
}

func money(amount int64, currency string) string {
	if currency == "usd" {
		return fmt.Sprintf("$%d.%02d", amount/100, amount%100)
	}
	return fmt.Sprintf("%d.%02d %s", amount/100, amount%100, strings.ToUpper(currency))
}

func (f *Fake) newInvoice(sub object, due, start, end int64) object {
	id := f.newID("in")
	var lines []any
	var subtotal int64
	trial := sub["status"] == "trialing"
	for _, raw := range sub["items"].(map[string]any)["data"].([]any) {
		it := raw.(map[string]any)
		price := f.data.Objects[it["price"].(string)]
		qty := jsonInt(it["quantity"])
		name := fmt.Sprint(f.data.Objects[fmt.Sprint(price["product"])]["name"])
		amount := jsonInt(price["unit_amount"]) * qty
		desc := fmt.Sprintf("%d × %s (at %s / %s)", qty, name, money(jsonInt(price["unit_amount"]), price["currency"].(string)),
			price["recurring"].(map[string]any)["interval"])
		if trial {
			amount, desc = 0, fmt.Sprintf("Trial period for %s", name)
		}
		subtotal += amount
		lines = append(lines, object{
			"id": f.newID("il"), "object": "line_item", "amount": amount, "currency": price["currency"],
			"description": desc, "discountable": true, "discounts": []any{}, "invoice": id, "livemode": false,
			"metadata": object{}, "period": object{"start": start, "end": end}, "price": it["price"],
			"proration": false, "quantity": qty, "subscription": sub["id"], "subscription_item": it["id"],
			"type": "subscription",
		})
	}
	customer := f.data.Objects[sub["customer"].(string)]
	f.data.Counters["_doppel_invoice_number"]++
	inv := object{
		"id": id, "object": "invoice", "account_country": "US", "amount_due": due, "amount_paid": due,
		"amount_remaining": int64(0), "attempt_count": int64(0), "attempted": due > 0,
		"billing_reason": "subscription_create", "collection_method": "charge_automatically", "created": f.now(),
		"currency": sub["currency"], "customer": sub["customer"], "customer_email": customer["email"],
		"customer_name": customer["name"], "default_payment_method": nil, "description": nil, "discounts": []any{},
		"hosted_invoice_url": nil, "invoice_pdf": nil, "livemode": false, "metadata": object{},
		"lines":  object{"object": "list", "data": lines, "has_more": false, "url": "/v1/invoices/" + id + "/lines"},
		"number": fmt.Sprintf("DOPPEL-%04d", f.data.Counters["_doppel_invoice_number"]),
		"paid":   true, "payment_intent": nil, "charge": nil, "period_start": f.now(), "period_end": f.now(),
		"status": "paid", "subscription": sub["id"], "subtotal": subtotal, "total": subtotal,
		"status_transitions": object{"finalized_at": f.now(), "paid_at": f.now(), "marked_uncollectible_at": nil, "voided_at": nil},
		"parent": object{"type": "subscription_details", "quote_details": nil,
			"subscription_details": object{"subscription": sub["id"], "metadata": copyValue(sub["metadata"])}},
	}
	if due > 0 {
		inv["attempt_count"] = int64(1)
	}
	if discount := mapParam(sub, "discount"); discount != nil {
		invoiceDiscount(inv, discount, couponAmount(mapParam(discount, "coupon"), subtotal))
	}
	f.data.Objects[id] = inv
	return inv
}

func (f *Fake) subscriptionHasPrice(sub object, price string) bool {
	for _, raw := range sub["items"].(map[string]any)["data"].([]any) {
		if raw.(map[string]any)["price"] == price {
			return true
		}
	}
	return false
}

var updateSubscriptionSpec = spec{"items": []spec{{"id": nil, "price": nil, "quantity": nil, "metadata": free, "deleted": nil}},
	"cancel_at_period_end": nil, "metadata": free, "default_payment_method": nil, "proration_behavior": nil,
	"description": nil, "payment_behavior": nil, "cancellation_details": spec{"comment": nil, "feedback": nil},
	"trial_end": nil, "coupon": nil, "discounts": subscriptionDiscountSpec}

func (f *Fake) updateSubscription(id string, p map[string]any) (object, *apiError) {
	sub, err := f.getKind("subscription", id)
	if err != nil {
		return nil, err
	}
	if err := check(p, updateSubscriptionSpec); err != nil {
		return nil, err
	}
	if sub["status"] == "canceled" {
		for k := range p {
			if k != "metadata" && k != "cancellation_details" && k != "expand" {
				return nil, fail(400, "invalid_request_error", "", k,
					"A canceled subscription can only update its cancellation_details and metadata.")
			}
		}
	}
	prorate, err := oneOf(p, "proration_behavior", "always_invoice", "create_prorations", "none")
	if err != nil {
		return nil, err
	}
	if b, err := oneOf(p, "payment_behavior", "allow_incomplete", "default_incomplete", "error_if_incomplete", "pending_if_incomplete"); err != nil {
		return nil, err
	} else if b == "default_incomplete" || b == "pending_if_incomplete" {
		return nil, unsupportedValue("payment_behavior", b)
	}
	cape, capeSet, err := boolParam(p, "cancel_at_period_end")
	if err != nil {
		return nil, err
	}
	before := f.views(sub)
	itemsList := sub["items"].(map[string]any)
	current := itemsList["data"].([]any)
	next := make([]any, len(current))
	copy(next, current)
	changedItems := false
	for i, raw := range listParam(p["items"]) {
		m := raw.(map[string]any)
		prefix := fmt.Sprintf("items[%d]", i)
		qty, qtySet, err := intParam(m, "quantity")
		if err != nil {
			return nil, err
		}
		price := str(m, "price")
		if price != "" {
			pr, err := f.ref("price", price, prefix+"[price]")
			if err != nil {
				return nil, err
			}
			rec, _ := pr["recurring"].(map[string]any)
			cur := f.data.Objects[current[0].(map[string]any)["price"].(string)]
			if rec == nil || pr["currency"] != cur["currency"] {
				return nil, fail(400, "invalid_request_error", "", prefix+"[price]",
					"All prices on a subscription must have the same `currency` and `recurring.interval`.")
			}
			if pr["active"] != true {
				return nil, fail(400, "invalid_request_error", "", prefix+"[price]", "The price specified is inactive. This field only accepts active prices.")
			}
		}
		itemID := str(m, "id")
		if itemID == "" {
			if price == "" {
				return nil, invalid(prefix+"[price]", "Missing required param: "+prefix+"[price].")
			}
			if !qtySet {
				qty = 1
			}
			next = append(next, f.newSubItem(id, subItem{price: price, qty: qty, metadata: metadata(m)},
				jsonInt(sub["current_period_start"]), jsonInt(sub["current_period_end"])))
			changedItems = true
			continue
		}
		found := -1
		for j, x := range next {
			if x.(map[string]any)["id"] == itemID {
				found = j
			}
		}
		if found < 0 {
			return nil, fail(400, "invalid_request_error", "resource_missing", prefix+"[id]",
				fmt.Sprintf("No such subscription item: '%s'", itemID))
		}
		if str(m, "deleted") == "true" {
			next = append(next[:found], next[found+1:]...)
			changedItems = true
			continue
		}
		it := copyValue(next[found]).(map[string]any)
		if price != "" && it["price"] != price {
			it["price"] = price
			changedItems = true
		}
		if qtySet && jsonInt(it["quantity"]) != qty {
			it["quantity"] = qty
			changedItems = true
		}
		if _, ok := m["metadata"]; ok {
			mergeMetadata(it, m)
			changedItems = true
		}
		next[found] = it
	}
	if len(next) == 0 {
		return nil, fail(400, "invalid_request_error", "", "items", "A subscription must have at least one active plan.")
	}
	endTrial, err := f.checkTrialEnd(sub, p)
	if err != nil {
		return nil, err
	}
	setCoupon, err := f.checkSubscriptionCoupon(sub, p)
	if err != nil {
		return nil, err
	}
	newInterval, cycleChanged, err := f.cycleChange(current, next)
	if err != nil {
		return nil, err
	}
	if s := sub["status"]; (s == "past_due" || s == "incomplete") && (cycleChanged || prorate == "always_invoice" && changedItems) {
		return nil, fail(400, "invalid_request_error", "", "items",
			fmt.Sprintf("doppel's fake Stripe does not support invoicing a change to a subscription that is %s; confirm the payment intent of its open invoice first", s))
	}
	var prorations []prorationLine
	unpaid := false
	resetCycle := cycleChanged && sub["status"] == "active"
	if resetCycle || (prorate == "always_invoice" && changedItems && sub["status"] == "active") {
		var due int64
		if resetCycle {
			prorations, due = f.cycleLines(sub, current, next, prorate != "none")
		} else {
			prorations, due = f.prorations(sub, current, next)
		}
		if unpaid, err = f.checkPayer(sub, p, due); err != nil {
			return nil, err
		}
	}
	if pm := str(p, "default_payment_method"); pm != "" {
		obj, err := f.paymentMethod(pm, sub["customer"].(string), "default_payment_method")
		if err != nil {
			return nil, err
		}
		sub["default_payment_method"] = obj["id"]
	}
	if changedItems {
		itemsList["data"] = next
	}
	if capeSet && cape != sub["cancel_at_period_end"] {
		sub["cancel_at_period_end"] = cape
		if cape {
			sub["cancel_at"], sub["canceled_at"] = sub["current_period_end"], f.now()
		} else {
			sub["cancel_at"], sub["canceled_at"] = nil, nil
		}
	}
	if cd, ok := p["cancellation_details"].(map[string]any); ok {
		details := sub["cancellation_details"].(map[string]any)
		for _, k := range []string{"comment", "feedback"} {
			if v, ok := cd[k].(string); ok {
				details[k] = nullable(v)
			}
		}
	}
	if d, ok := p["description"].(string); ok {
		sub["description"] = nullable(d)
	}
	mergeMetadata(sub, p)
	if setCoupon != nil {
		setCoupon()
	}
	if resetCycle {
		start := f.clock().UTC()
		f.setPeriod(sub, start.Unix(), addInterval(start, newInterval.interval, newInterval.count).Unix())
		sub["billing_cycle_anchor"] = start.Unix()
	}
	var paid []func()
	if len(prorations) > 0 {
		f.noteFlexibleBilling(sub)
		inv, due := f.newProrationInvoice(sub, prorations)
		sub["latest_invoice"] = inv["id"]
		pay, err := f.payInvoice(sub, inv, due, unpaid)
		if err != nil {
			return nil, err
		}
		paid = append(paid, pay)
	}
	if endTrial != nil {
		pay, err := endTrial()
		if err != nil {
			return nil, err
		}
		if pay != nil {
			paid = append(paid, pay)
		}
	}
	if f.changedSince(before, sub) {
		f.emitChange("customer.subscription.updated", sub, before)
	}
	for _, pay := range paid {
		pay()
	}
	return sub, nil
}

func equalJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func (f *Fake) cancelSubscription(id string, p map[string]any) (object, *apiError) {
	sub, err := f.getKind("subscription", id)
	if err != nil {
		return nil, err
	}
	if err := check(p, spec{"invoice_now": nil, "prorate": nil, "cancellation_details": spec{"comment": nil, "feedback": nil}}); err != nil {
		return nil, err
	}
	if str(p, "invoice_now") == "true" {
		return nil, unsupportedValue("invoice_now", "true")
	}
	if sub["status"] == "canceled" {
		return nil, fail(400, "invalid_request_error", "", "", fmt.Sprintf("This subscription (%s) is already canceled.", id))
	}
	sub["status"] = "canceled"
	sub["canceled_at"], sub["ended_at"] = f.now(), f.now()
	details := sub["cancellation_details"].(map[string]any)
	details["reason"] = "cancellation_requested"
	if cd, ok := p["cancellation_details"].(map[string]any); ok {
		for _, k := range []string{"comment", "feedback"} {
			if v, ok := cd[k].(string); ok {
				details[k] = nullable(v)
			}
		}
	}
	f.emit("customer.subscription.deleted", sub)
	return sub, nil
}

var portalFeatures = spec{
	"customer_update":       spec{"enabled": nil, "allowed_updates": free},
	"invoice_history":       spec{"enabled": nil},
	"payment_method_update": spec{"enabled": nil},
	"subscription_cancel": spec{"enabled": nil, "mode": nil, "proration_behavior": nil,
		"cancellation_reason": spec{"enabled": nil, "options": free}},
	"subscription_update": spec{"enabled": nil, "default_allowed_updates": free, "proration_behavior": nil,
		"products": []spec{{"product": nil, "prices": free}}, "schedule_at_period_end": free},
}

func (f *Fake) createPortalConfig(p map[string]any) (object, *apiError) {
	if err := check(p, spec{"business_profile": spec{"headline": nil, "privacy_policy_url": nil, "terms_of_service_url": nil},
		"features": portalFeatures, "default_return_url": nil, "metadata": free, "login_page": spec{"enabled": nil}}); err != nil {
		return nil, err
	}
	if _, ok := p["features"]; !ok {
		return nil, invalid("features", "Missing required param: features.")
	}
	bp := mapParam(p, "business_profile")
	login := false
	if lp := mapParam(p, "login_page"); lp != nil && lp["enabled"] == "true" {
		login = true
	}
	isDefault := len(f.ofKind("bpc", "billing_portal.configuration")) == 0
	c := object{
		"id": f.newID("bpc"), "object": "billing_portal.configuration", "active": true, "is_default": isDefault,
		"application": nil, "created": f.now(), "updated": f.now(), "livemode": false, "metadata": metadata(p),
		"default_return_url": nullable(str(p, "default_return_url")),
		"business_profile": object{"headline": nullable(str(bp, "headline")),
			"privacy_policy_url": nullable(str(bp, "privacy_policy_url")), "terms_of_service_url": nullable(str(bp, "terms_of_service_url"))},
		"features":   portalFeatureValues(mapParam(p, "features")),
		"login_page": object{"enabled": login, "url": nil},
	}
	f.data.Objects[c["id"].(string)] = c
	return c, nil
}

func portalFeatureValues(given map[string]any) object {
	out := object{}
	for name := range portalFeatures {
		g := mapParam(given, name)
		feature := object{"enabled": g["enabled"] == "true"}
		for k, v := range g {
			if k == "enabled" {
				continue
			}
			feature[k] = typedForm(k, v)
		}
		out[name] = feature
	}
	return out
}

func typedForm(key string, v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := object{}
		for k, x := range v {
			out[k] = typedForm(k, x)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = typedForm("", x)
		}
		return out
	case string:
		if key == "enabled" {
			return v == "true"
		}
		switch key {
		case "allowed_updates", "default_allowed_updates", "options", "prices":
			return listParam(v)
		}
	}
	return v
}

func (f *Fake) createPortalSession(p map[string]any) (object, *apiError) {
	if err := check(p, spec{"customer": nil, "return_url": nil, "configuration": nil, "locale": nil}); err != nil {
		return nil, err
	}
	customer := str(p, "customer")
	if customer == "" {
		return nil, invalid("customer", "Missing required param: customer.")
	}
	if _, err := f.ref("customer", customer, "customer"); err != nil {
		return nil, err
	}
	var conf object
	if id := str(p, "configuration"); id != "" {
		c, err := f.ref("billing_portal.configuration", id, "configuration")
		if err != nil {
			return nil, err
		}
		conf = c
	} else {
		for _, c := range f.ofKind("bpc", "billing_portal.configuration") {
			if c["is_default"] == true {
				conf = c
			}
		}
	}
	if conf == nil {
		return nil, fail(400, "invalid_request_error", "", "",
			"No configuration provided and your test mode default configuration has not been created. Provide a configuration or create your default by saving your customer portal settings in test mode.")
	}
	returnURL := str(p, "return_url")
	if returnURL == "" {
		returnURL, _ = conf["default_return_url"].(string)
	}
	s := object{
		"id": f.newID("bps"), "object": "billing_portal.session", "configuration": conf["id"], "created": f.now(),
		"customer": customer, "livemode": false, "locale": nullable(str(p, "locale")), "on_behalf_of": nil,
		"return_url": nullable(returnURL), "flow": nil, "url": nil,
	}
	f.data.Objects[s["id"].(string)] = s
	return s, nil
}

func (f *Fake) serveHosted(w http.ResponseWriter, r *http.Request, recorded chan struct{}) bool {
	page, id, ok := hostedPage(r.URL.Path)
	if !ok {
		return false
	}
	var query any
	if len(r.URL.RawQuery) > 0 {
		query = record.Form(r.URL.Query())
	}
	call := record.Call{Service: "stripe", Kind: record.Request, Method: r.Method, Path: r.URL.Path, Query: query}
	f.mu.Lock()
	f.recorded = recorded
	end, endPage := f.actAs(f.pageOwner(id)), f.beginPage(id)
	location, apiErr := f.hosted(r.Method, page, id, r.URL.Query())
	endPage()
	end()
	call.APIVersionWarnings = f.takeNotes()
	f.recorded = nil
	f.mu.Unlock()
	for _, w := range call.APIVersionWarnings {
		f.rec.Warn("fake Stripe", w)
	}
	if apiErr != nil {
		body := writeJSON(w, apiErr.status, apiErr.body)
		call.Status = apiErr.status
		call.Response = record.Body("application/json", body)
	} else if location == "" {
		body := "<!DOCTYPE html><html><head><title>3D Secure</title></head><body><p>Authentication finished. This payment has no return_url to go back to.</p></body></html>"
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Doppel-Service", "fake stripe")
		w.Write([]byte(body))
		call.Status = http.StatusOK
		call.Response = body
	} else {
		w.Header().Set("Location", location)
		w.Header().Set("Doppel-Service", "fake stripe")
		w.WriteHeader(http.StatusSeeOther)
		call.Status = http.StatusSeeOther
		call.Response = object{"location": location}
	}
	f.rec.Add(call)
	return true
}

func hostedPage(path string) (page, id string, ok bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case len(parts) == 2 && parts[0] == "checkout" && strings.HasPrefix(parts[1], "cs_"):
		return "pay", parts[1], true
	case len(parts) == 3 && parts[0] == "checkout" && strings.HasPrefix(parts[1], "cs_") && parts[2] == "cancel":
		return "cancel", parts[1], true
	case len(parts) == 2 && parts[0] == "3d_secure" && strings.HasPrefix(parts[1], "pi_"):
		return "3ds", parts[1], true
	case len(parts) == 2 && parts[0] == "billing_portal" && strings.HasPrefix(parts[1], "bps_"):
		return "portal", parts[1], true
	}
	return "", "", false
}

func (f *Fake) hosted(method, page, id string, q url.Values) (string, *apiError) {
	if method != "GET" {
		return "", fail(405, "invalid_request_error", "", "", "doppel's fake Stripe hosted pages answer GET only")
	}
	if page == "3ds" {
		return f.authenticate(id, q)
	}
	if page == "portal" {
		s, err := f.getKind("billing_portal.session", id)
		if err != nil {
			return "", err
		}
		ret, _ := s["return_url"].(string)
		if ret == "" {
			return "", fail(400, "invalid_request_error", "", "return_url", "This portal session has no return_url to go back to.")
		}
		return ret, nil
	}
	s, err := f.getKind("checkout.session", id)
	if err != nil {
		return "", err
	}
	if s["status"] != "open" {
		return "", fail(400, "invalid_request_error", "checkout_session_not_open", "",
			fmt.Sprintf("This Checkout Session is %s; only an open session can be paid or cancelled.", s["status"]))
	}
	if page == "cancel" {
		cancel, _ := s["cancel_url"].(string)
		if cancel == "" {
			return "", fail(400, "invalid_request_error", "", "cancel_url", "This Checkout Session has no cancel_url.")
		}
		return cancel, nil
	}
	v, err := visitorOf(q)
	if err != nil {
		return "", err
	}
	if err := f.completeSession(s, v); err != nil {
		return "", err
	}
	return strings.ReplaceAll(s["success_url"].(string), "{CHECKOUT_SESSION_ID}", id), nil
}
