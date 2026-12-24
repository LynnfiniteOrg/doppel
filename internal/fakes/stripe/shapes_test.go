package stripe

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func (h *harness) subscribe(params ...string) string {
	h.t.Helper()
	if !slices.Contains(params, "default_payment_method") {
		params = append(params, "default_payment_method", "pm_card_visa")
	}
	return h.ok("POST", "/v1/subscriptions", params...)["id"].(string)
}

func (h *harness) monthly(amount string) string {
	h.t.Helper()
	return h.ok("POST", "/v1/prices", "currency", "usd", "unit_amount", amount, "recurring[interval]", "month", "product_data[name]", "Plan "+amount)["id"].(string)
}

func TestExpandByVersion(t *testing.T) {
	const always, never, forever = "", "9999", "9999"
	h := newHarness(t, t.TempDir())
	h.version = "2024-06-20"
	customer, price := h.ok("POST", "/v1/customers")["id"].(string), h.monthly("1200")
	coupon := func(percent string) string {
		return h.ok("POST", "/v1/coupons", "percent_off", percent, "duration", "forever")["id"].(string)
	}
	item := []string{"customer", customer, "items[0][price]", price}
	tenth, gone := coupon("10"), coupon("20")
	session := func(params ...string) string {
		s := h.ok("POST", "/v1/checkout/sessions", append([]string{"mode", "subscription", "success_url", "http://x", "line_items[0][price]", price, "line_items[0][quantity]", "1"}, params...)...)
		return "/v1/checkout/sessions/" + s["id"].(string)
	}
	sub := func(params ...string) string { return "/v1/subscriptions/" + h.subscribe(append(item, params...)...) }
	bought := func(coupon string) string {
		path := session("customer", customer, "discounts[0][coupon]", coupon)
		h.visit(h.ok("GET", path)["url"].(string))
		return "/v1/subscriptions/" + h.ok("GET", path)["subscription"].(string)
	}
	paths := map[string]string{
		"plain": sub(), "trial": sub("trial_period_days", "7"), "free": "/v1/subscriptions/" + h.subscribe("customer", customer, "items[0][price]", h.monthly("0")), "discounted": bought(tenth), "deleted coupon": bought(gone),
		"session": session("discounts[0][coupon]", tenth), "plain session": session(), "customer": "/v1/customers/" + customer,
	}
	h.ok("DELETE", "/v1/coupons/"+gone)
	pi := h.ok("GET", paths["plain"], "expand[0]", "latest_invoice.payment_intent")["latest_invoice"].(map[string]any)["payment_intent"].(map[string]any)
	paths["payment"], paths["charge"] = "/v1/payment_intents/"+pi["id"].(string), "/v1/charges/"+pi["latest_charge"].(string)
	var versions []string
	for _, date := range []string{v2022Aug, v2022Nov, basil, clover} {
		versions = append(versions, supportedVersions[slices.Index(supportedVersions, date)-1], date)
	}
	versions = append(versions, latestVersion().shape)
	for _, row := range []struct{ on, expand, from, until string }{
		{"plain", "latest_invoice.payment_intent", always, basil},
		{"trial", "latest_invoice.payment_intent", always, basil},
		{"trial", "latest_invoice.payment_intent.latest_charge", always, basil},
		{"free", "latest_invoice.payment_intent", always, basil},
		{"plain", "latest_invoice.confirmation_secret", basil, forever},
		{"trial", "latest_invoice.confirmation_secret", basil, forever},
		{"free", "latest_invoice.confirmation_secret", basil, forever},
		{"plain", "latest_invoice.payments", basil, forever},
		{"trial", "latest_invoice.payments", basil, forever},
		{"plain", "latest_invoice.payments latest_invoice.payments", basil, forever},
		{"discounted", "discounts", always, forever},
		{"plain", "discounts", always, forever},
		{"discounted", "discounts discounts", always, forever},
		{"discounted", "discounts.coupon", always, clover},
		{"discounted", "discounts.source.coupon", clover, forever},
		{"discounted", "discounts discounts.coupon", always, clover},
		{"discounted", "discounts discounts.source.coupon", clover, forever},
		{"discounted", "discounts.source.coupon discounts", clover, forever},
		{"discounted", "latest_invoice latest_invoice.discounts", always, forever},
		{"discounted", "latest_invoice.discounts latest_invoice.discounts.source.coupon", clover, forever},
		{"deleted coupon", "discounts.coupon", always, clover},
		{"deleted coupon", "discounts.source.coupon", clover, forever},
		{"plain", "customer customer.invoice_settings.default_payment_method", always, forever},
		{"plain", "default_payment_method default_payment_method.customer", always, forever},
		{"plain", "items.data.price.product", always, forever},
		{"plain", "schedule", always, forever},
		{"plain", "latest_invoice.made_up", never, forever},
		{"plain", "items.data.made_up", never, forever},
		{"discounted", "discounts.made_up", never, forever},
		{"discounted", "discounts discounts.made_up", never, forever},
		{"session", "discounts.coupon", always, forever},
		{"session", "discounts.coupon discounts.coupon", always, forever},
		{"session", "discounts.promotion_code", always, forever},
		{"session", "discounts", never, forever},
		{"session", "payment_intent", always, forever},
		{"session", "payment_intent.latest_charge", always, forever},
		{"session", "line_items line_items.data.price.product", always, forever},
		{"plain session", "subscription.latest_invoice", always, forever},
		{"payment", "latest_charge", always, forever},
		{"payment", "latest_charge.refunds", always, forever},
		{"payment", "customer payment_method", always, forever},
		{"payment", "invoice", always, basil},
		{"payment", "invoice.subscription", always, basil},
		{"charge", "refunds payment_intent.customer", always, forever},
		{"charge", "invoice", always, basil},
		{"customer", "subscriptions subscriptions.data.latest_invoice", always, forever},
		{"customer", "made_up", never, forever},
	} {
		var params []string
		for i, path := range strings.Fields(row.expand) {
			params = append(params, fmt.Sprintf("expand[%d]", i), path)
		}
		for _, version := range versions {
			status, out := h.callAs(version, "GET", paths[row.on], params...)
			if want := version >= row.from && version < row.until; (status == 200) != want || status != 200 && status != 400 {
				t.Errorf("%s: %s of %s: %d %v", version, row.expand, row.on, status, out["error"])
			}
		}
	}
	for _, name := range []string{"discounted", "deleted coupon"} {
		want := map[string]string{"discounted": tenth, "deleted coupon": gone}[name]
		_, out := h.callAs(latestVersion().shape, "GET", paths[name], "expand[0]", "discounts", "expand[1]", "discounts.source.coupon")
		if got := field(out["discounts"].([]any)[0].(map[string]any), "source", "coupon", "id"); got != want {
			t.Errorf("%s: coupon %v, want %s", name, got, want)
		}
	}
	_, out := h.callAs(latestVersion().shape, "GET", paths["session"], "expand[0]", "discounts.coupon")
	if got := field(out["discounts"].([]any)[0].(map[string]any), "coupon", "id"); got != tenth {
		t.Errorf("a session's coupon: %v", got)
	}
}

func TestMovedFieldsKeepTheirValues(t *testing.T) {
	const old = "2025-02-24.acacia"
	now := latestVersion().shape
	h := newHarness(t, t.TempDir())
	h.version = old
	get := func(version, path string, params ...string) map[string]any {
		t.Helper()
		status, out := h.callAs(version, "GET", path, params...)
		if status != 200 {
			t.Fatalf("%s %s: %d %v", version, path, status, out)
		}
		return out
	}
	same := func(what string, was, is any) {
		t.Helper()
		if was == nil || fmt.Sprint(was) != fmt.Sprint(is) {
			t.Errorf("%s: %v before, %v now", what, was, is)
		}
	}
	customer, cheap, dear := h.ok("POST", "/v1/customers")["id"].(string), h.monthly("800"), h.monthly("1200")
	h.ok("POST", "/v1/coupons", "percent_off", "50", "duration", "forever")
	coupon := h.ok("POST", "/v1/coupons", "percent_off", "10", "duration", "forever")["id"].(string)
	h.ok("POST", "/v1/payment_intents", "amount", "700", "currency", "usd", "confirm", "true", "payment_method", "pm_card_visa", "return_url", "http://x")
	sub := "/v1/subscriptions/" + h.subscribe("customer", customer, "items[0][price]", cheap, "items[0][quantity]", "2")
	h.ok("POST", sub, "coupon", coupon)
	itemID := get(old, sub)["items"].(map[string]any)["data"].([]any)[0].(map[string]any)["id"].(string)
	first := get(old, sub)["latest_invoice"].(string)
	h.ok("POST", sub, "items[0][id]", itemID, "items[0][price]", dear, "proration_behavior", "always_invoice")
	second := get(old, sub)["latest_invoice"].(string)
	unpaid := get(old, "/v1/subscriptions/"+h.subscribe("customer", customer, "items[0][price]", cheap, "default_payment_method", "pm_card_chargeCustomerFail"))["latest_invoice"].(string)

	source := field(get(now, sub, "expand[0]", "discounts")["discounts"].([]any)[0].(map[string]any), "source", "coupon")
	same("the discount's coupon", field(get(old, sub), "discount", "coupon", "id"), source)
	same("the discount's coupon", coupon, source)
	prorations := map[any]int{}
	for _, id := range []string{first, second, unpaid} {
		path := "/v1/invoices/" + id
		was, is := get(old, path), get(now, path, "expand[0]", "payments", "expand[1]", "confirmation_secret")
		same("subscription", was["subscription"], field(is, "parent", "subscription_details", "subscription"))
		wasLines, isLines := field(was, "lines", "data").([]any), field(is, "lines", "data").([]any)
		if len(wasLines) == 0 || len(wasLines) != len(isLines) {
			t.Fatalf("%s: %d lines before, %d now", id, len(wasLines), len(isLines))
		}
		for i := range wasLines {
			a, b := wasLines[i].(map[string]any), isLines[i].(map[string]any)
			parent := b["parent"].(map[string]any)
			details := parent[parent["type"].(string)].(map[string]any)
			same("price", field(a, "price", "id"), field(b, "pricing", "price_details", "price"))
			same("product", field(a, "price", "product"), field(b, "pricing", "price_details", "product"))
			same("unit price", field(a, "price", "unit_amount_decimal"), field(b, "pricing", "unit_amount_decimal"))
			same("subtotal", a["amount"], b["subtotal"])
			same("proration", a["proration"], details["proration"])
			same("line subscription", a["subscription"], details["subscription"])
			same("line type", a["type"], map[any]string{"subscription_item_details": "subscription", "invoice_item_details": "invoiceitem"}[parent["type"]])
			prorations[a["proration"]]++
		}
		payments := field(is, "payments", "data").([]any)
		if len(payments) != 1 {
			t.Fatalf("%s: payments %v", id, payments)
		}
		payment := payments[0].(map[string]any)
		status := "open"
		if was["paid"] == true {
			status = "paid"
			same("amount paid", was["amount_paid"], payment["amount_paid"])
		}
		same("payment status", status, payment["status"])
		same("payment intent", was["payment_intent"], field(payment, "payment", "payment_intent"))
		intent := get(old, "/v1/payment_intents/"+was["payment_intent"].(string))
		same("the payment's invoice", id, intent["invoice"])
		same("client secret", intent["client_secret"], field(is, "confirmation_secret", "client_secret"))
		if was["charge"] != nil {
			same("the charge's invoice", id, get(old, "/v1/charges/"+was["charge"].(string))["invoice"])
		}
		oldest := get("2020-08-27", "/v1/payment_intents/"+was["payment_intent"].(string))
		charges := field(oldest, "charges", "data").([]any)
		if len(charges) != 1 || charges[0].(map[string]any)["payment_intent"] != was["payment_intent"] {
			t.Errorf("%s: charges of its payment: %v", id, charges)
		}
	}
	if prorations[true] == 0 || prorations[false] == 0 {
		t.Fatalf("the invoices need lines with and without proration: %v", prorations)
	}
}

func TestListsLookUpInvoicesOnce(t *testing.T) {
	h := newHarness(t, t.TempDir())
	h.version = "2020-08-27"
	h.f.data.Objects = map[string]object{}
	for i := 1; i <= 5000; i++ {
		pi, ch, in := fmt.Sprintf("pi_doppel%014d", i), fmt.Sprintf("ch_doppel%014d", i), fmt.Sprintf("in_doppel%014d", i)
		h.f.data.Objects[pi] = object{"id": pi, "object": "payment_intent", "status": "succeeded", "latest_charge": ch}
		h.f.data.Objects[ch] = object{"id": ch, "object": "charge", "status": "succeeded", "payment_intent": pi}
		h.f.data.Objects[in] = object{"id": in, "object": "invoice", "payment_intent": pi, "charge": ch}
	}
	end := h.f.onlyReading()
	defer end()
	page, err := list("/v1/payment_intents", h.f.ofKind("pi", "payment_intent"), map[string]any{"limit": "100"})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range h.f.renderAs(page, "2020-08-27")["data"].([]any) {
		pi := x.(map[string]any)
		want := strings.TrimPrefix(pi["id"].(string), "pi_")
		if pi["invoice"] != "in_"+want || field(pi, "charges", "data").([]any)[0].(map[string]any)["invoice"] != "in_"+want {
			t.Fatalf("%v", pi)
		}
	}
	if n := len(h.f.index.groups); n != 4 {
		t.Fatalf("%d lookups were built, want one each for invoices by payment and by charge, charges and refunds", n)
	}
}

func TestDeletedCouponsStayWithTheirDiscount(t *testing.T) {
	h := newHarness(t, t.TempDir())
	price := h.monthly("1200")
	save := func(percent string) {
		h.ok("POST", "/v1/coupons", "id", "SAVE", "percent_off", percent, "duration", "forever")
	}
	session := func(coupon string, params ...string) string {
		s := h.ok("POST", "/v1/checkout/sessions", append([]string{"success_url", "http://x", "discounts[0][coupon]", coupon, "line_items[0][quantity]", "1"}, params...)...)
		return "/v1/checkout/sessions/" + s["id"].(string)
	}
	buy := func(coupon string) (string, string) {
		path := session(coupon, "mode", "subscription", "line_items[0][price]", price)
		h.visit(h.ok("GET", path)["url"].(string))
		return path, "/v1/subscriptions/" + h.ok("GET", path)["subscription"].(string)
	}
	check := func(when, path, expand, percent string, redeemed float64) {
		t.Helper()
		out := h.ok("GET", path, "expand[0]", expand)
		if inv, ok := out["latest_invoice"].(map[string]any); ok {
			out = inv
		}
		d := out["discounts"].([]any)[0].(map[string]any)
		if source, ok := d["source"].(map[string]any); ok {
			d = source
		}
		c, _ := d["coupon"].(map[string]any)
		if fmt.Sprint(c["percent_off"]) != percent || c["times_redeemed"] != redeemed {
			t.Fatalf("%s, %s of %s: %v, want %s%% redeemed %v times", when, expand, path, c, percent, redeemed)
		}
	}
	save("10")
	firstSession, first := buy("SAVE")
	secondSession, second := buy("SAVE")
	open := session("SAVE", "mode", "subscription", "line_items[0][price]", price)
	once := session("SAVE", "mode", "payment", "line_items[0][price_data][currency]", "usd", "line_items[0][price_data][unit_amount]", "500", "line_items[0][price_data][product_data][name]", "Mug")
	h.visit(h.ok("GET", once)["url"].(string))
	check("before", first, "discounts.source.coupon", "10", 2)
	h.ok("POST", "/v1/coupons", "id", "KEPT", "percent_off", "25", "duration", "forever")
	_, kept := buy("KEPT")
	h.ok("DELETE", "/v1/coupons/SAVE")
	check("another coupon was deleted", kept, "discounts.source.coupon", "25", 1)
	old := func(when string) {
		t.Helper()
		for range 20 {
			check(when, first, "discounts.source.coupon", "10", 0)
			check(when, second, "discounts.source.coupon", "10", 1)
			check(when, first, "latest_invoice.discounts.source.coupon", "10", 0)
			check(when, firstSession, "discounts.coupon", "10", 0)
			check(when, secondSession, "discounts.coupon", "10", 1)
			check(when, open, "discounts.coupon", "10", 2)
			check(when, once, "discounts.coupon", "10", 2)
		}
	}
	old("deleted")
	save("50")
	_, third := buy("SAVE")
	old("another coupon has the ID")
	check("new", third, "discounts.source.coupon", "50", 1)
	h.ok("DELETE", "/v1/coupons/SAVE")
	old("both deleted")
	check("both deleted", third, "discounts.source.coupon", "50", 0)
}

func TestTheSameDiscountIsReadFromTheSamePlace(t *testing.T) {
	h := newHarness(t, t.TempDir())
	for i := range 20 {
		id := fmt.Sprintf("in_doppel%014d", 20-i)
		h.f.data.Objects[id] = object{"id": id, "object": "invoice", "discount": object{"id": "di_1", "object": "discount", "start": 20 - i}}
	}
	for range 50 {
		if d, ok := h.f.findDiscount("di_1"); !ok || d["start"] != 1 {
			t.Fatalf("%v", d)
		}
	}
}
