package paddle

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

var taxCategories = []string{"standard", "digital-goods", "ebooks", "implementation-services", "professional-services",
	"saas", "software-programming-services", "training-services", "website-hosting"}

var (
	cycleSpec   = spec{"interval": nil, "frequency": nil}
	moneySpec   = spec{"amount": nil, "currency_code": nil}
	productSpec = spec{"name": nil, "tax_category": nil, "description": nil, "type": nil, "image_url": nil, "custom_data": free}
	priceSpec   = spec{"description": nil, "product_id": nil, "unit_price": moneySpec, "name": nil, "type": nil,
		"billing_cycle": cycleSpec, "trial_period": cycleSpec, "tax_mode": nil, "unit_price_overrides": free,
		"quantity": spec{"minimum": nil, "maximum": nil}, "custom_data": free}
	customerSpec = spec{"email": nil, "name": nil, "locale": nil, "custom_data": free}
	addressSpec  = spec{"country_code": nil, "description": nil, "first_line": nil, "second_line": nil, "city": nil,
		"postal_code": nil, "region": nil, "custom_data": free}
	businessSpec = spec{"name": nil, "company_number": nil, "tax_identifier": nil, "contacts": []spec{{"name": nil, "email": nil}}, "custom_data": free}
)

func withStatus(s spec) spec {
	out := spec{"status": nil}
	for k, v := range s {
		if k != "product_id" {
			out[k] = v
		}
	}
	return out
}

var (
	emailPattern   = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
	countryPattern = regexp.MustCompile(`^[A-Z]{2}$`)
	currency       = regexp.MustCompile(`^[A-Z]{3}$`)
)

func (f *Fake) catalog(q request, prefix, kind string) result {
	p := q.parts
	switch {
	case len(p) == 1 && q.method == "POST":
		return f.createEntity(prefix, kind, "", q.body)
	case len(p) == 1 && q.method == "GET":
		return f.listEntities(q, prefix, kind, "")
	case len(p) == 2 && q.method == "GET":
		return f.getEntity(q, prefix, kind, p[1])
	case len(p) == 2 && q.method == "PATCH":
		return f.updateEntity(prefix, kind, p[1], q.body, q.query)
	}
	return failed(routeMissing(q.method, q.path))
}

func (f *Fake) customerChild(q request) result {
	p := q.parts
	if _, err := f.get("ctm", p[1]); err != nil {
		return failed(err)
	}
	prefix, kind := "add", "address"
	if p[2] == "businesses" {
		prefix, kind = "biz", "business"
	}
	switch {
	case len(p) == 3 && q.method == "POST":
		return f.createEntity(prefix, kind, p[1], q.body)
	case len(p) == 3 && q.method == "GET":
		return f.listEntities(q, prefix, kind, p[1])
	case len(p) == 4 && q.method == "GET":
		o, err := f.get(prefix, p[3])
		if err != nil || o["customer_id"] != p[1] {
			return failed(notFound(p[3]))
		}
		return f.getEntity(q, prefix, kind, p[3])
	case len(p) == 4 && q.method == "PATCH":
		o, err := f.get(prefix, p[3])
		if err != nil || o["customer_id"] != p[1] {
			return failed(notFound(p[3]))
		}
		return f.updateEntity(prefix, kind, p[3], q.body, q.query)
	}
	return failed(routeMissing(q.method, q.path))
}

var specs = map[string]spec{"product": productSpec, "price": priceSpec, "customer": customerSpec, "address": addressSpec, "business": businessSpec}

var required = map[string][]string{"product": {"name", "tax_category"}, "price": {"description", "product_id", "unit_price"},
	"customer": {"email"}, "address": {"country_code"}, "business": {"name"}}

func (f *Fake) createEntity(prefix, kind, customer string, body any) result {
	if err := check(body, specs[kind]); err != nil {
		return failed(err)
	}
	b := obj(body)
	for _, k := range required[kind] {
		if b[k] == nil || b[k] == "" {
			return failed(invalidField(k, "is required"))
		}
	}
	o := object{"id": f.newID(prefix), "status": "active", "custom_data": nil, "import_meta": nil,
		"created_at": f.now(), "updated_at": f.now()}
	switch kind {
	case "product":
		for k, v := range (object{"name": nil, "description": nil, "type": "standard", "tax_category": nil, "image_url": nil}) {
			o[k] = v
		}
	case "price":
		for k, v := range (object{"name": nil, "type": "standard", "billing_cycle": nil, "trial_period": nil, "tax_mode": "account_setting",
			"unit_price_overrides": []any{}, "quantity": object{"minimum": 1, "maximum": 100}}) {
			o[k] = v
		}
	case "customer":
		for k, v := range (object{"name": nil, "marketing_consent": false, "locale": "en"}) {
			o[k] = v
		}
	case "address":
		for k, v := range (object{"customer_id": customer, "description": nil, "first_line": nil, "second_line": nil, "city": nil, "postal_code": nil, "region": nil}) {
			o[k] = v
		}
	case "business":
		for k, v := range (object{"customer_id": customer, "company_number": nil, "tax_identifier": nil, "contacts": []any{}}) {
			o[k] = v
		}
	}
	if err := f.apply(kind, o, b, true); err != nil {
		return failed(err)
	}
	f.data.Objects[o["id"].(string)] = o
	f.emit(kind+".created", f.render(o, nil))
	return created(f.render(o, nil))
}

func (f *Fake) updateEntity(prefix, kind, id string, body any, query url.Values) result {
	if len(query) > 0 {
		return failed(unsupported("include", "query parameters on an update"))
	}
	o, err := f.get(prefix, id)
	if err != nil {
		return failed(err)
	}
	if err := check(body, withStatus(specs[kind])); err != nil {
		return failed(err)
	}
	next := copyValue(o).(object)
	if err := f.apply(kind, next, obj(body), false); err != nil {
		return failed(err)
	}
	if err := oneOf(obj(body), "status", "active", "archived"); err != nil {
		return failed(err)
	}
	if s, present := obj(body)["status"]; present {
		next["status"] = s
	}
	next["updated_at"] = f.now()
	f.data.Objects[id] = next
	f.emit(kind+".updated", f.render(next, nil))
	return ok(f.render(next, nil))
}

func (f *Fake) apply(kind string, o, b object, create bool) *apiError {
	if v, present := b["custom_data"]; present && v != nil && obj(v) == nil {
		return invalidField("custom_data", "must be an object or null")
	}
	switch kind {
	case "product":
		if err := oneOf(b, "tax_category", taxCategories...); err != nil {
			return err
		}
		if err := oneOf(b, "type", "standard", "custom"); err != nil {
			return err
		}
	case "price":
		if err := oneOf(b, "type", "standard", "custom"); err != nil {
			return err
		}
		if err := oneOf(b, "tax_mode", "account_setting", "external", "internal"); err != nil {
			return err
		}
		if id := str(b, "product_id"); create {
			if _, err := f.get("pro", id); err != nil {
				return err
			}
		}
		if u, present := b["unit_price"]; present {
			m := obj(u)
			if _, valid := amount(m["amount"]); !valid {
				return invalidField("unit_price.amount", "must be a string of digits, the amount in the currency's lowest denomination")
			}
			if !currency.MatchString(str(m, "currency_code")) {
				return invalidField("unit_price.currency_code", "must be a three-letter currency code")
			}
		}
		for _, k := range []string{"billing_cycle", "trial_period"} {
			if v, present := b[k]; present && v != nil {
				c := obj(v)
				if err := oneOf(c, "interval", "day", "week", "month", "year"); err != nil || c["interval"] == nil {
					return invalidField(k+".interval", "must be one of: day, week, month, year")
				}
				if n, valid := intOf(c["frequency"]); !valid || n < 1 {
					return invalidField(k+".frequency", "must be a positive integer")
				}
			}
		}
		if overrides := list(b["unit_price_overrides"]); len(overrides) > 0 {
			return unsupported("unit_price_overrides", "unit price overrides")
		}
		if qty := obj(b["quantity"]); qty != nil {
			lo, okLo := intOf(qty["minimum"])
			hi, okHi := intOf(qty["maximum"])
			if !okLo || !okHi || lo < 1 || hi < lo {
				return invalidField("quantity", "minimum and maximum must be integers, 1 <= minimum <= maximum")
			}
		}
	case "customer":
		if e, present := b["email"]; present {
			email, _ := e.(string)
			if !emailPattern.MatchString(email) {
				return invalidField("email", "must be a valid email address")
			}
			for _, c := range f.ofKind("ctm") {
				if strings.EqualFold(str(c, "email"), email) && c["id"] != o["id"] {
					return requestError(409, "customer_already_exists", fmt.Sprintf("customer email conflicts with customer of id %s", c["id"]))
				}
			}
		}
	case "address":
		if c, present := b["country_code"]; present {
			code, _ := c.(string)
			if !countryPattern.MatchString(code) {
				return invalidField("country_code", "must be a two-letter ISO 3166-1 alpha-2 country code")
			}
		}
	}
	for k, v := range b {
		if k != "status" {
			o[k] = copyValue(v)
		}
	}
	return nil
}

func (f *Fake) getEntity(q request, prefix, kind, id string) result {
	o, err := f.get(prefix, id)
	if err != nil {
		return failed(err)
	}
	inc, err := f.entityIncludes(kind, q.query)
	if err != nil {
		return failed(err)
	}
	for k := range q.query {
		if k != "include" {
			return failed(unsupported(k, "the query parameter "+k+" on "+q.path))
		}
	}
	return ok(f.render(o, inc))
}

func (f *Fake) entityIncludes(kind string, query url.Values) (map[string]bool, *apiError) {
	switch kind {
	case "product":
		return includes(query, "prices")
	case "price":
		return includes(query, "product")
	}
	return includes(query)
}

var filters = map[string]map[string]bool{
	"product":  {"id": true, "status": true, "tax_category": true, "type": true, "include": true},
	"price":    {"id": true, "product_id": true, "status": true, "recurring": true, "type": true, "include": true},
	"customer": {"id": true, "email": true, "status": true, "search": true},
	"address":  {"id": true, "status": true, "search": true},
	"business": {"id": true, "status": true, "search": true},
}

func (f *Fake) listEntities(q request, prefix, kind, customer string) result {
	inc, err := f.entityIncludes(kind, q.query)
	if err != nil {
		return failed(err)
	}
	keep := func(o object, query url.Values) (bool, *apiError) {
		if customer != "" && o["customer_id"] != customer {
			return false, nil
		}
		if !inList(query, "id", str(o, "id")) || !inList(query, "status", str(o, "status")) ||
			!inList(query, "tax_category", str(o, "tax_category")) || !inList(query, "type", str(o, "type")) ||
			!inList(query, "product_id", str(o, "product_id")) {
			return false, nil
		}
		if e := query.Get("email"); e != "" && !inList(url.Values{"e": {strings.ToLower(e)}}, "e", strings.ToLower(str(o, "email"))) {
			return false, nil
		}
		if r := query.Get("recurring"); r != "" {
			if r != "true" && r != "false" {
				return false, invalidField("recurring", "must be true or false")
			}
			if (o["billing_cycle"] != nil) != (r == "true") {
				return false, nil
			}
		}
		if s := strings.ToLower(query.Get("search")); s != "" {
			found := false
			for _, k := range []string{"id", "name", "email", "first_line", "city", "company_number"} {
				found = found || strings.Contains(strings.ToLower(str(o, k)), s)
			}
			if !found {
				return false, nil
			}
		}
		return true, nil
	}
	return f.page(q, f.ofKind(prefix), filters[kind], keep, func(o object) object { return f.render(o, inc) })
}

func (f *Fake) render(o object, inc map[string]bool) object {
	out := visible(o)
	if inc["prices"] {
		prices := []any{}
		for _, p := range f.ofKind("pri") {
			if p["product_id"] == o["id"] {
				prices = append(prices, visible(p))
			}
		}
		out["prices"] = prices
	}
	if inc["product"] {
		if p, found := f.data.Objects[str(o, "product_id")]; found {
			out["product"] = visible(p)
		}
	}
	return out
}
