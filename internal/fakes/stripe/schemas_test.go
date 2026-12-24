package stripe

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type schema struct {
	Ref      string             `json:"ref"`
	Null     bool               `json:"null"`
	Type     string             `json:"type"`
	Enum     []any              `json:"enum"`
	Any      []*schema          `json:"any"`
	Items    *schema            `json:"items"`
	Props    map[string]*schema `json:"props"`
	Required []string           `json:"required"`
	Open     bool               `json:"open"`
	Other    bool               `json:"other"`
}

type schemas map[string]*schema

func officialSchemas(t *testing.T) map[string]schemas {
	t.Helper()
	file, err := os.Open(filepath.Join("testdata", "schemas.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	var steps []struct {
		Version string
		Changed schemas
		Gone    []string
	}
	if err := json.NewDecoder(unzipped).Decode(&steps); err != nil {
		t.Fatal(err)
	}
	out, now := map[string]schemas{}, schemas{}
	for _, step := range steps {
		now = maps.Clone(now)
		maps.Copy(now, step.Changed)
		for _, name := range step.Gone {
			delete(now, name)
		}
		out[step.Version] = now
	}
	if got := slices.Sorted(maps.Keys(out)); !slices.Equal(got, supportedVersions) {
		t.Fatalf("the schemas cover %v", got)
	}
	return out
}

type mismatch struct{ object, path, problem string }

func (m mismatch) String() string { return m.object + " " + m.path + ": " + m.problem }

func (s schemas) resolve(x *schema) *schema {
	for x != nil && x.Ref != "" {
		x = s[x.Ref]
	}
	return x
}

func (s schemas) nullable(x *schema) bool {
	if x.Null {
		return true
	}
	r := s.resolve(x)
	return r == nil || r.Null || slices.ContainsFunc(r.Any, s.nullable)
}

func (s schemas) check(v any, x *schema, object, path string, out map[mismatch]bool) {
	add := func(problem string) { out[mismatch{object, path, problem}] = true }
	if v == nil {
		if !s.nullable(x) {
			add("null not allowed")
		}
		return
	}
	r := s.resolve(x)
	if r == nil {
		return
	}
	if len(r.Any) > 0 {
		s.checkAny(v, r.Any, object, path, out)
		return
	}
	switch v := v.(type) {
	case map[string]any:
		if r.Type != "object" {
			add("is an object, not " + r.Type)
			return
		}
		s.checkFields(v, r, object, path, out)
	case []any:
		if r.Type != "array" {
			add("is a list, not " + r.Type)
			return
		}
		for _, item := range v {
			s.check(item, r.Items, object, path+"[]", out)
		}
	case string:
		if r.Type != "string" {
			add("is a string, not " + r.Type)
		} else if len(r.Enum) > 0 && !slices.Contains(r.Enum, any(v)) {
			add("value " + v + " not listed")
		}
	case bool:
		if r.Type != "boolean" {
			add("is a boolean, not " + r.Type)
		}
	case float64:
		if r.Type != "integer" && r.Type != "number" {
			add("is a number, not " + r.Type)
		}
	}
}

func (s schemas) checkAny(v any, options []*schema, object, path string, out map[mismatch]bool) {
	var best map[mismatch]bool
	bestScore := 0
	for _, option := range options {
		r := s.resolve(option)
		if m, ok := v.(map[string]any); ok && m["object"] != nil && r != nil && r.Props["object"] != nil && !slices.Contains(r.Props["object"].Enum, m["object"]) {
			continue
		}
		found := map[mismatch]bool{}
		s.check(v, option, object, path, found)
		score := len(found)
		for m := range found {
			if m.path == path && strings.HasPrefix(m.problem, "is ") {
				score += 1000
			}
		}
		if best == nil || score < bestScore {
			best, bestScore = found, score
		}
	}
	if best == nil {
		out[mismatch{object, path, "matches no alternative"}] = true
	}
	maps.Copy(out, best)
}

func (s schemas) checkFields(v map[string]any, r *schema, object, path string, out map[mismatch]bool) {
	if r.Other || r.Props == nil {
		return
	}
	if name, ok := v["object"].(string); ok && name != "list" {
		object, path = name, ""
	}
	at := func(k string) string { return strings.TrimPrefix(path+"."+k, ".") }
	for _, k := range r.Required {
		if _, ok := v[k]; !ok {
			out[mismatch{object, at(k), "missing"}] = true
		}
	}
	for k, value := range v {
		if p := r.Props[k]; p != nil {
			s.check(value, p, object, at(k), out)
		} else if !r.Open {
			out[mismatch{object, at(k), "not in this version"}] = true
		}
	}
}

func objectsIn(v any, visit func(kind string, obj map[string]any)) {
	switch v := v.(type) {
	case map[string]any:
		if kind, ok := v["object"].(string); ok && v["deleted"] != true && kind != "list" {
			visit(kind, v)
		}
		for _, x := range v {
			objectsIn(x, visit)
		}
	case []any:
		for _, x := range v {
			objectsIn(x, visit)
		}
	}
}

func (h *harness) everyAnswer() []any {
	h.t.Helper()
	id := func(o map[string]any) string { return o["id"].(string) }
	page := func(s map[string]any, query string) {
		h.t.Helper()
		if status, body := h.visit(s["url"].(string) + query); status != 303 {
			h.t.Fatalf("checkout: %d %s", status, body)
		}
	}
	product := h.ok("POST", "/v1/products", "name", "Plus", "marketing_features[0][name]", "Support")
	price := func(amount string) string {
		return id(h.ok("POST", "/v1/prices", "product", id(product), "unit_amount", amount, "currency", "usd", "recurring[interval]", "month"))
	}
	base, plus := price("800"), price("1200")
	coupon := h.ok("POST", "/v1/coupons", "percent_off", "10", "duration", "once")
	paid := h.ok("POST", "/v1/checkout/sessions", "mode", "payment", "success_url", "http://x", "line_items[0][price_data][currency]", "usd",
		"line_items[0][price_data][unit_amount]", "500", "line_items[0][price_data][product_data][name]", "Mug", "line_items[0][quantity]", "2",
		"invoice_creation[enabled]", "true", "shipping_address_collection[allowed_countries][0]", "US")
	page(paid, "")
	h.ok("GET", "/v1/checkout/sessions/"+id(paid), "expand[0]", "line_items", "expand[1]", "payment_intent")
	session := h.ok("POST", "/v1/checkout/sessions", "mode", "subscription", "success_url", "http://x", "line_items[0][price]", base, "line_items[0][quantity]", "1",
		"discounts[0][coupon]", id(coupon))
	page(session, "")
	session = h.ok("GET", "/v1/checkout/sessions/"+id(session), "expand[0]", "subscription", "expand[1]", "invoice", "expand[2]", "customer")
	sub := session["subscription"].(map[string]any)
	h.ok("GET", "/v1/subscriptions/"+id(sub), "expand[0]", "discounts", "expand[1]", "latest_invoice.discounts")
	item := sub["items"].(map[string]any)["data"].([]any)[0].(map[string]any)
	h.ok("POST", "/v1/subscriptions/"+id(sub), "items[0][id]", id(item), "items[0][price]", plus, "proration_behavior", "always_invoice")
	invoices := h.ok("GET", "/v1/invoices")["data"].([]any)
	if h.version >= basil {
		h.ok("GET", "/v1/invoices/"+id(invoices[0].(map[string]any)), "expand[0]", "payments", "expand[1]", "confirmation_secret")
	}
	h.ok("POST", "/v1/billing_portal/configurations", "business_profile[headline]", "x", "features[subscription_update][enabled]", "true",
		"features[subscription_update][default_allowed_updates][0]", "price", "features[subscription_update][products][0][product]", id(product),
		"features[subscription_update][products][0][prices][0]", base)
	h.ok("DELETE", "/v1/subscriptions/"+id(sub))
	for _, intent := range h.ok("GET", "/v1/payment_intents")["data"].([]any) {
		h.ok("GET", "/v1/charges/"+intent.(map[string]any)["latest_charge"].(string))
	}
	h.ok("POST", "/v1/refunds", "payment_intent", id(h.ok("GET", "/v1/payment_intents")["data"].([]any)[0].(map[string]any)))
	h.ok("GET", "/v1/charges")
	var out []any
	for _, call := range h.recorded(record.Request) {
		out = append(out, call.Response)
	}
	for _, hook := range h.recorded(record.Webhook) {
		if eventVersionOf(hook) != h.version {
			h.t.Fatalf("a webhook has version %q", eventVersionOf(hook))
		}
		out = append(out, hook.Request.(map[string]any)["data"].(map[string]any)["object"])
	}
	return out
}

func answersOf(t *testing.T, version string) []any {
	t.Helper()
	h := newHarness(t, t.TempDir())
	h.version = version
	return h.everyAnswer()
}

func TestAnswersFitTheOfficialSchemas(t *testing.T) {
	official := officialSchemas(t)
	b, err := os.ReadFile(filepath.Join("testdata", "schema-gaps.txt"))
	if err != nil {
		t.Fatal(err)
	}
	allowed, used := map[string]bool{}, map[string]bool{}
	for _, line := range strings.Split(strings.ReplaceAll(string(b), "\r", ""), "\n") {
		if line != "" {
			allowed[line] = true
		}
	}
	bad := map[string][]string{}
	fields := map[string]bool{}
	for _, version := range supportedVersions {
		found := map[mismatch]bool{}
		for _, answer := range answersOf(t, version) {
			objectsIn(answer, func(kind string, obj map[string]any) {
				if s := official[version][kind]; s != nil {
					official[version].check(obj, s, kind, "", found)
				}
			})
		}
		for m := range found {
			if m.problem == "not in this version" && fields[m.object+" "+m.path] {
				m.problem = "gone since an earlier version"
			}
			used[m.String()] = true
			if !allowed[m.String()] {
				bad[m.String()] = append(bad[m.String()], version)
			}
		}
		for kind, s := range official[version] {
			official[version].fields(s, kind, "", 0, fields)
		}
	}
	for _, m := range slices.Sorted(maps.Keys(bad)) {
		t.Errorf("%s (%s to %s)", m, bad[m][0], bad[m][len(bad[m])-1])
	}
	for _, m := range slices.Sorted(maps.Keys(allowed)) {
		if !used[m] {
			t.Errorf("fixed, so take it out of schema-gaps.txt: %s", m)
		}
	}
}

func (s schemas) fields(x *schema, object, path string, depth int, out map[string]bool) {
	r := s.resolve(x)
	if r == nil || r.Other || depth > 6 || path != "" && r.Props["id"] != nil && r.Props["object"] != nil {
		return
	}
	for k, p := range r.Props {
		at := strings.TrimPrefix(path+"."+k, ".")
		out[object+" "+at] = true
		s.fields(p, object, at, depth+1, out)
	}
	if r.Items != nil {
		s.fields(r.Items, object, path+"[]", depth+1, out)
	}
	for _, option := range r.Any {
		s.fields(option, object, path, depth+1, out)
	}
}

func hasField(v any, path string) bool {
	k, rest, more := strings.Cut(path, ".")
	if list, ok := v.([]any); ok {
		return slices.ContainsFunc(list, func(x any) bool { return hasField(x, path) })
	}
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	want, valued := "", false
	if !more {
		k, want, valued = strings.Cut(k, "=")
	}
	x, ok := m[k]
	if !ok || !more {
		return ok && (!valued || fmt.Sprint(x) == want)
	}
	return hasField(x, rest)
}

func TestAnswersChangeOnTheirDate(t *testing.T) {
	const always, forever = "", "9999"
	rows := []struct{ object, field, from, until string }{
		{"checkout.session", "shipping", always, v2022Aug},
		{"checkout.session", "shipping_cost", v2022Aug, forever},
		{"checkout.session", "shipping_details", v2022Aug, basil},
		{"checkout.session", "collected_information", basil, forever},
		{"checkout.session", "ui_mode=hosted", always, dahlia},
		{"checkout.session", "ui_mode=hosted_page", dahlia, forever},
		{"customer", "default_currency", always, v2022Aug},
		{"payment_intent", "charges", always, v2022Nov},
		{"payment_intent", "latest_charge", always, forever},
		{"payment_intent", "invoice", always, basil},
		{"charge", "refunds", always, v2022Nov},
		{"charge", "invoice", always, basil},
		{"product", "features", v2023Aug, v2024Apr},
		{"product", "marketing_features", v2024Apr, forever},
		{"invoice", "rendering_options", always, v2024Apr},
		{"invoice", "rendering", v2024Apr, forever},
		{"invoice", "amount_shipping", v2022Nov, forever},
		{"invoice", "issuer", v2024Apr, forever},
		{"invoice", "discount", always, basil},
		{"invoice", "subscription", always, basil},
		{"invoice", "subscription_details", v2022Nov, basil},
		{"invoice", "parent", basil, forever},
		{"invoice", "payment_intent", always, basil},
		{"invoice", "charge", always, basil},
		{"invoice", "paid", always, basil},
		{"invoice", "paid_out_of_band", always, basil},
		{"invoice", "application_fee_amount", always, basil},
		{"invoice", "transfer_data", always, basil},
		{"invoice", "tax", always, basil},
		{"invoice", "total_tax_amounts", always, basil},
		{"invoice", "total_taxes", basil, forever},
		{"invoice", "payments", basil, forever},
		{"invoice", "confirmation_secret", basil, forever},
		{"invoice", "amount_overpaid", basil, forever},
		{"invoice", "amount_paid_off_stripe", dahliaMay, forever},
		{"line_item", "price", always, basil},
		{"line_item", "plan", always, basil},
		{"line_item", "type", always, basil},
		{"line_item", "proration", always, basil},
		{"line_item", "proration_details", always, basil},
		{"line_item", "subscription_item", always, basil},
		{"line_item", "invoice_item", always, basil},
		{"line_item", "tax_amounts", always, basil},
		{"line_item", "tax_rates", always, basil},
		{"line_item", "pricing.price_details.price", basil, forever},
		{"line_item", "parent.subscription_item_details", basil, forever},
		{"line_item", "taxes", basil, forever},
		{"line_item", "subtotal", cloverJan, forever},
		{"subscription", periodStart, always, basil},
		{"subscription", periodEnd, always, basil},
		{"subscription", "discount", always, basil},
		{"subscription", "invoice_settings", v2024Apr, forever},
		{"subscription", "billing_mode", basilJune, forever},
		{"subscription", "billing_schedules", dahliaMay, forever},
		{"subscription_item", periodStart, basil, forever},
		{"subscription_item", periodEnd, basil, forever},
		{"price", "recurring.aggregate_usage", always, basil},
		{"plan", "aggregate_usage", always, basil},
		{"discount", "coupon", always, clover},
		{"discount", "source.coupon", clover, forever},
		{"billing_portal.configuration", "features.subscription_update.products.adjustable_quantity", basilJuly, forever},
		{"billing_portal.configuration", "features.subscription_update.trial_update_behavior", clover, forever},
		{"billing_portal.configuration", "features.subscription_pause", endiveOct, forever},
		{"billing_portal.configuration", "features.subscription_pause.duration", endiveOct, forever},
	}
	for _, version := range supportedVersions {
		has := map[string]bool{}
		for _, answer := range answersOf(t, version) {
			objectsIn(answer, func(kind string, obj map[string]any) {
				for _, row := range rows {
					if row.object == kind && hasField(obj, row.field) {
						has[row.object+" "+row.field] = true
					}
				}
			})
		}
		for _, row := range rows {
			want := version >= row.from && version < row.until
			if row.field == "features.subscription_pause" {
				want = want || version < v2024Apr
			}
			if has[row.object+" "+row.field] != want {
				t.Errorf("%s: %s %s is there: %v, want %v", version, row.object, row.field, !want, want)
			}
		}
	}
}
