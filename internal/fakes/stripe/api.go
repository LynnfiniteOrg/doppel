package stripe

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type spec map[string]any

type anyValue struct{}

var free = anyValue{}

func check(p map[string]any, s spec) *apiError {
	return checkIn(p, s, "")
}

func checkIn(p map[string]any, s spec, prefix string) *apiError {
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		name := k
		if prefix != "" {
			name = prefix + "[" + k + "]"
		}
		want, ok := s[k]
		if !ok && k != "expand" {
			return fail(400, "invalid_request_error", "parameter_unknown", name, fmt.Sprintf("Received unknown parameter: %s", name))
		}
		switch want := want.(type) {
		case spec:
			if m, ok := p[k].(map[string]any); ok {
				if err := checkIn(m, want, name); err != nil {
					return err
				}
			} else if p[k] != "" {
				return fail(400, "invalid_request_error", "parameter_invalid_string", name, fmt.Sprintf("Invalid object: %s must be a hash", name))
			}
		case []spec:
			for i, item := range listParam(p[k]) {
				m, ok := item.(map[string]any)
				if !ok {
					return fail(400, "invalid_request_error", "parameter_invalid_string", name, fmt.Sprintf("Invalid array: %s must be an array of hashes", name))
				}
				if err := checkIn(m, want[0], fmt.Sprintf("%s[%d]", name, i)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func listParam(v any) []any {
	switch v := v.(type) {
	case []any:
		return v
	case nil:
		return nil
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			a, _ := strconv.Atoi(keys[i])
			b, _ := strconv.Atoi(keys[j])
			return a < b
		})
		out := make([]any, 0, len(v))
		for _, k := range keys {
			out = append(out, v[k])
		}
		return out
	case string:
		if v == "" {
			return nil
		}
	}
	return []any{v}
}

func strings_(v any) []string {
	var out []string
	for _, x := range listParam(v) {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func boolParam(p map[string]any, key string) (value, set bool, err *apiError) {
	v, ok := p[key]
	if !ok {
		return false, false, nil
	}
	switch v {
	case "true", true:
		return true, true, nil
	case "false", false:
		return false, true, nil
	}
	return false, false, fail(400, "invalid_request_error", "parameter_invalid_boolean", key, fmt.Sprintf("Invalid boolean: %v", v))
}

func intParam(p map[string]any, key string) (int64, bool, *apiError) {
	v, ok := p[key]
	if !ok || v == "" {
		return 0, false, nil
	}
	n, ok := integer(v)
	if !ok {
		return 0, false, fail(400, "invalid_request_error", "parameter_invalid_integer", key, fmt.Sprintf("Invalid integer: %v", v))
	}
	return n, true, nil
}

func oneOf(p map[string]any, key string, values ...string) (string, *apiError) {
	v := str(p, key)
	if v == "" {
		return "", nil
	}
	for _, ok := range values {
		if v == ok {
			return v, nil
		}
	}
	return "", fail(400, "invalid_request_error", "parameter_invalid_string", key,
		fmt.Sprintf("Invalid %s: must be one of %s", key, strings.Join(values, ", ")))
}

func unsupportedValue(param, value string) *apiError {
	return fail(400, "invalid_request_error", "", param,
		fmt.Sprintf("doppel's fake Stripe does not support %s=%s", param, value))
}

func mergeMetadata(obj object, p map[string]any) {
	v, ok := p["metadata"]
	if !ok {
		return
	}
	if v == "" {
		obj["metadata"] = object{}
		return
	}
	m, _ := v.(map[string]any)
	existing, _ := obj["metadata"].(map[string]any)
	if existing == nil {
		existing = object{}
	}
	for k, x := range m {
		if x == "" {
			delete(existing, k)
		} else {
			existing[k] = x
		}
	}
	obj["metadata"] = existing
}

func seq(id string) int {
	i := strings.LastIndex(id, "doppel")
	if i < 0 {
		return 0
	}
	n, _ := strconv.Atoi(id[i+len("doppel"):])
	return n
}

func (f *Fake) ofKind(prefix, kind string) []object {
	var out []object
	for id, obj := range f.data.Objects {
		if strings.HasPrefix(id, prefix+"_") && obj["object"] == kind && f.visible(obj) {
			out = append(out, obj)
		}
	}
	sortNewestFirst(out)
	return out
}

func sortNewestFirst(objs []object) {
	sort.Slice(objs, func(i, j int) bool {
		a, b := objs[i]["id"].(string), objs[j]["id"].(string)
		if sa, sb := seq(a), seq(b); sa != sb {
			return sa > sb
		}
		return a > b
	})
}

var listParams = spec{"limit": nil, "starting_after": nil, "ending_before": nil}

func list(url string, items []object, p map[string]any) (object, *apiError) {
	limit := int64(10)
	if n, ok, err := intParam(p, "limit"); err != nil {
		return nil, err
	} else if ok {
		if n < 1 || n > 100 {
			return nil, fail(400, "invalid_request_error", "parameter_invalid_integer", "limit",
				"Invalid integer: limit must be between 1 and 100")
		}
		limit = n
	}
	after, before := str(p, "starting_after"), str(p, "ending_before")
	if after != "" && before != "" {
		return nil, fail(400, "invalid_request_error", "", "ending_before",
			"You may only specify one of these parameters: ending_before, starting_after.")
	}
	index := func(id string) (int, *apiError) {
		for i, o := range items {
			if o["id"] == id {
				return i, nil
			}
		}
		param := "starting_after"
		if id == before {
			param = "ending_before"
		}
		return 0, fail(400, "invalid_request_error", "resource_missing", param, fmt.Sprintf("No such object: '%s'", id))
	}
	var page []object
	hasMore := false
	switch {
	case after != "":
		i, err := index(after)
		if err != nil {
			return nil, err
		}
		rest := items[i+1:]
		hasMore = int64(len(rest)) > limit
		page = rest[:min(int64(len(rest)), limit)]
	case before != "":
		i, err := index(before)
		if err != nil {
			return nil, err
		}
		rest := items[:i]
		start := max(0, int64(len(rest))-limit)
		hasMore = start > 0
		page = rest[start:]
	default:
		hasMore = int64(len(items)) > limit
		page = items[:min(int64(len(items)), limit)]
	}
	data := make([]any, len(page))
	for i, o := range page {
		data[i] = o
	}
	return object{"object": "list", "data": data, "has_more": hasMore, "url": url, listTotalKey: int64(len(items))}, nil
}

func (f *Fake) lookup(id string) (object, bool) {
	if obj, ok := f.data.Objects[id]; ok && f.visible(obj) {
		return obj, true
	}
	if strings.HasPrefix(id, "pm_card_") {
		return f.testPaymentMethod(id, nil), true
	}
	if strings.HasPrefix(id, "di_") {
		return f.findDiscount(id)
	}
	return nil, false
}

func (f *Fake) present(obj object, p map[string]any) (object, *apiError) {
	defer f.onlyReading()()
	out := f.render(obj)
	for _, path := range strings_(p["expand"]) {
		if path == "total_count" && obj["object"] == "list" {
			if f.since(basil) {
				return nil, fail(400, "invalid_request_error", "property_forbidden", "expand", "This property cannot be expanded because it is no longer available (total_count).")
			}
			out[path] = obj[listTotalKey]
			continue
		}
		parts := strings.Split(path, ".")
		if len(parts) > 4 {
			return nil, fail(400, "invalid_request_error", "", "expand",
				fmt.Sprintf("You cannot expand more than 4 levels of a property. Property: %s", path))
		}
		if err := f.expand(out, parts, path); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func notExpandable(path string) *apiError {
	return fail(400, "invalid_request_error", "", "expand", fmt.Sprintf("This property cannot be expanded (%s).", path))
}

func (f *Fake) expand(obj object, parts []string, path string) *apiError {
	field := parts[0]
	v, ok := obj[field]
	if !ok {
		if v, ok = f.virtual(obj, field); !ok {
			return notExpandable(path)
		}
		obj[field] = v
	}
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		target, ok := f.lookup(x)
		if !ok && field == "coupon" {
			target, ok = f.deletedCoupon(x)
		}
		if !ok {
			return notExpandable(path)
		}
		expanded := f.render(target)
		obj[field] = expanded
		if len(parts) > 1 {
			return f.expand(expanded, parts[1:], path)
		}
		return nil
	case map[string]any:
		if len(parts) == 1 {
			if obj["object"] == "list" && field == "data" {
				return notExpandable(path)
			}
			return nil
		}
		return f.expand(x, parts[1:], path)
	case []any:
		if field == "discounts" && obj["object"] != "checkout.session" {
			for i, item := range x {
				id, isID := item.(string)
				if !isID {
					continue
				}
				d, ok := f.lookup(id)
				if !ok {
					return notExpandable(path)
				}
				x[i] = f.render(d)
			}
			if len(parts) == 1 {
				return nil
			}
		}
		if len(parts) == 1 {
			return notExpandable(path)
		}
		for _, item := range x {
			m, ok := item.(map[string]any)
			if !ok {
				return notExpandable(path)
			}
			if err := f.expand(m, parts[1:], path); err != nil {
				return err
			}
		}
		return nil
	}
	return notExpandable(path)
}

func copyValue(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = copyValue(x)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = copyValue(x)
		}
		return out
	}
	return v
}

const hidden = "_doppel_"

func visible(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			if !strings.HasPrefix(k, hidden) {
				out[k] = visible(x)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = visible(x)
		}
		return out
	}
	return v
}

func (f *Fake) render(obj object) object {
	out := visible(obj).(map[string]any)
	switch out["object"] {
	case "list", "search_result":
		for i, item := range out["data"].([]any) {
			if m, ok := item.(map[string]any); ok {
				out["data"].([]any)[i] = f.render(m)
			}
		}
	case "subscription":
		f.renderItems(out["items"])
		if items := out["items"].(map[string]any)["data"].([]any); len(items) == 1 {
			item := items[0].(map[string]any)
			out["plan"], out["quantity"] = item["plan"], item["quantity"]
		} else {
			out["plan"], out["quantity"] = nil, nil
		}
	case "invoice":
		f.renderItems(out["lines"])
	case "item":
		f.embedPrice(out)
	case "checkout.session":
		out["url"] = nil
		if out["status"] == "open" {
			out["url"] = f.baseURL() + "/checkout/" + out["id"].(string)
		}
	case "billing_portal.session":
		out["url"] = f.baseURL() + "/billing_portal/" + out["id"].(string)
	case "customer":
		f.renderCustomer(out)
	}
	f.renderExtras(out)
	f.reshape(out, obj)
	return out
}

func (f *Fake) renderItems(v any) {
	m, _ := v.(map[string]any)
	if m == nil {
		return
	}
	items, _ := m["data"].([]any)
	for _, item := range items {
		if it, ok := item.(map[string]any); ok {
			stored := copyValue(it).(object)
			f.embedPrice(it)
			f.reshape(it, stored)
		}
	}
	m["total_count"] = int64(len(items))
}

func (f *Fake) embedPrice(item object) {
	id, ok := item["price"].(string)
	if !ok {
		return
	}
	price, ok := f.data.Objects[id]
	if !ok {
		return
	}
	item["price"] = f.render(price)
	if item["object"] == "subscription_item" || item["object"] == "line_item" {
		item["plan"] = f.planOf(price)
	}
}

func (f *Fake) planOf(price object) any {
	rec, ok := price["recurring"].(map[string]any)
	if !ok {
		return nil
	}
	plan := object{
		"id": price["id"], "object": planShape, "active": price["active"], "amount": price["unit_amount"],
		"amount_decimal": price["unit_amount_decimal"], "billing_scheme": "per_unit", "created": price["created"],
		"currency": price["currency"], "interval": rec["interval"], "interval_count": rec["interval_count"],
		"livemode": false, "metadata": copyValue(price["metadata"]), "nickname": price["nickname"],
		"product": price["product"], "trial_period_days": rec["trial_period_days"], "usage_type": rec["usage_type"],
		"aggregate_usage": nil, "meter": nil, "tiers_mode": nil, "transform_usage": nil,
	}
	f.reshape(plan, plan)
	return plan
}

func (f *Fake) virtual(obj object, field string) (any, bool) {
	if obj["object"] == "checkout.session" && field == "line_items" {
		stored := f.data.Objects[obj["id"].(string)]
		items, _ := f.lineItems(stored)
		l, _ := list("/v1/checkout/sessions/"+obj["id"].(string)+"/line_items", items, map[string]any{"limit": "100"})
		return f.render(l), true
	}
	stored := f.data.Objects[str(obj, "id")]
	switch {
	case stored == nil:
	case obj["object"] == "charge" && field == "refunds":
		return f.refundsOf(str(obj, "id")), true
	case obj["object"] == "invoice" && field == "payments" && f.shape() >= basil:
		return f.invoicePayments(stored), true
	case obj["object"] == "invoice" && field == "confirmation_secret" && f.shape() >= basil:
		return f.confirmationSecret(stored), true
	}
	if obj["object"] == "customer" && field == "subscriptions" {
		return f.customerSubscriptions(obj["id"].(string)), true
	}
	return nil, false
}

func jsonInt(v any) int64 {
	n, _ := integer(v)
	return n
}
