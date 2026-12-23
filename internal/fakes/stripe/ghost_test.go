package stripe

import (
	"strings"
	"testing"
)

func (h *harness) ghostCheckout(price string, extra ...string) map[string]any {
	h.t.Helper()
	params := append([]string{
		"payment_method_types[0]", "card", "managed_payments[enabled]", "false",
		"success_url", "http://ghost.test/?stripe=success", "cancel_url", "http://ghost.test/?stripe=cancel",
		"allow_promotion_codes", "false", "automatic_tax[enabled]", "false",
		"metadata[name]", "Ada", "metadata[newsletters]", "[]", "metadata[requestSrc]", "portal",
		"subscription_data[trial_from_plan]", "true", "subscription_data[items][0][plan]", price,
		"subscription_data[metadata][attribution_type]", "url", "subscription_data[metadata][referrer_source]", "Direct",
	}, extra...)
	return h.ok("POST", "/v1/checkout/sessions", params...)
}

func TestGhostCustomerSubscriptions(t *testing.T) {
	h := ghostHarness(t, t.TempDir())
	_, plus := h.seedPlans()
	s := h.ok("POST", "/v1/checkout/sessions", "mode", "subscription", "line_items[0][price]", plus["id"].(string),
		"line_items[0][quantity]", "1", "success_url", "http://ghost.test/ok", "customer_email", "ada@example.com")
	h.visit(s["url"].(string))
	s = h.ok("GET", "/v1/checkout/sessions/"+s["id"].(string))
	cusID := s["customer"].(string)

	plain := h.ok("GET", "/v1/customers/"+cusID)
	if _, ok := plain["subscriptions"]; ok {
		t.Fatalf("subscriptions without expand: %v", plain)
	}
	is := plain["invoice_settings"].(map[string]any)
	if v, ok := is["default_payment_method"]; !ok || v != nil || plain["email"] != "ada@example.com" || plain["name"] != nil {
		t.Fatalf("customer: %v", plain)
	}

	c := h.ok("GET", "/v1/customers/"+cusID, "expand[0]", "subscriptions")
	subs := c["subscriptions"].(map[string]any)
	if subs["object"] != "list" || subs["url"] != "/v1/customers/"+cusID+"/subscriptions" || subs["has_more"] != false ||
		subs["total_count"] != float64(1) || len(subs["data"].([]any)) != 1 {
		t.Fatalf("subscriptions: %v", subs)
	}
	sub := subs["data"].([]any)[0].(map[string]any)
	if sub["default_payment_method"] == nil {
		t.Fatalf("subscription: %v", sub)
	}
	if _, ok := sub["default_payment_method"].(string); !ok {
		t.Fatalf("default_payment_method is expanded without being asked: %v", sub["default_payment_method"])
	}

	c = h.ok("GET", "/v1/customers/"+cusID, "expand[0]", "subscriptions.data.default_payment_method", "expand[1]", "subscriptions")
	sub = c["subscriptions"].(map[string]any)["data"].([]any)[0].(map[string]any)
	for _, k := range []string{"id", "status", "customer", "start_date", "current_period_end", "cancel_at_period_end",
		"cancellation_details", "trial_start", "trial_end", "discount", "metadata"} {
		if _, ok := sub[k]; !ok {
			t.Errorf("subscription lacks %s", k)
		}
	}
	if sub["status"] != "active" || sub["customer"] != cusID || sub["start_date"] != float64(clock.Unix()) ||
		sub["current_period_end"] != float64(clock.AddDate(0, 1, 0).Unix()) || sub["cancel_at_period_end"] != false ||
		sub["trial_start"] != nil || sub["discount"] != nil {
		t.Fatalf("subscription: %v", sub)
	}
	price := sub["items"].(map[string]any)["data"].([]any)[0].(map[string]any)["price"].(map[string]any)
	if price["id"] != plus["id"] || price["product"] != plus["product"] || price["active"] != true || price["nickname"] != nil ||
		price["unit_amount"] != float64(1200) || price["currency"] != "usd" || price["type"] != "recurring" ||
		price["recurring"].(map[string]any)["interval"] != "month" {
		t.Fatalf("price: %v", price)
	}
	card := sub["default_payment_method"].(map[string]any)["card"].(map[string]any)
	if card["last4"] != "4242" || card["brand"] != "visa" || card["exp_month"] != float64(12) || card["exp_year"] != float64(2029) {
		t.Fatalf("card: %v", card)
	}

	h.ok("DELETE", "/v1/subscriptions/"+sub["id"].(string))
	c = h.ok("GET", "/v1/customers/"+cusID, "expand[0]", "subscriptions")
	if subs := c["subscriptions"].(map[string]any); len(subs["data"].([]any)) != 0 || subs["total_count"] != float64(0) {
		t.Fatalf("after cancel: %v", subs)
	}
	other := h.ok("POST", "/v1/customers", "email", "bob@example.com")
	c = h.ok("GET", "/v1/customers/"+other["id"].(string), "expand[]", "subscriptions")
	if subs := c["subscriptions"].(map[string]any); subs["object"] != "list" || len(subs["data"].([]any)) != 0 {
		t.Fatalf("no subscriptions: %v", subs)
	}
	e := h.fails(400, "", "GET", "/v1/customers/"+cusID, "expand[0]", "sources")
	if !strings.Contains(e["message"].(string), "cannot be expanded (sources)") {
		t.Fatalf("sources: %v", e)
	}
}

func TestGhostPortalConfiguration(t *testing.T) {
	h := ghostHarness(t, t.TempDir())
	ghostFeatures := []string{"features[invoice_history][enabled]", "true", "features[payment_method_update][enabled]", "true",
		"features[subscription_cancel][enabled]", "false", "default_return_url", "http://ghost.test/"}
	created := h.ok("POST", "/v1/billing_portal/configurations",
		append([]string{"business_profile[headline]", "Subscription & payment details"}, ghostFeatures...)...)
	id := created["id"].(string)
	features := created["features"].(map[string]any)
	cancel := features["subscription_cancel"].(map[string]any)
	update := features["subscription_update"].(map[string]any)
	if features["invoice_history"].(map[string]any)["enabled"] != true || cancel["enabled"] != false ||
		cancel["mode"] != "at_period_end" || cancel["proration_behavior"] != "none" ||
		cancel["cancellation_reason"].(map[string]any)["enabled"] != false || update["enabled"] != false ||
		len(update["products"].([]any)) != 0 || features["customer_update"].(map[string]any)["allowed_updates"] == nil ||
		features["subscription_pause"].(map[string]any)["enabled"] != false {
		t.Fatalf("features: %v", features)
	}
	for _, k := range []string{"active", "application", "business_profile", "created", "default_return_url", "features",
		"is_default", "livemode", "login_page", "metadata", "updated", "name"} {
		if _, ok := created[k]; !ok {
			t.Errorf("configuration lacks %s", k)
		}
	}

	updated := h.ok("POST", "/v1/billing_portal/configurations/"+id, append(ghostFeatures[:6:6], "default_return_url", "http://ghost.test/new/")...)
	if updated["id"] != id || updated["default_return_url"] != "http://ghost.test/new/" ||
		updated["business_profile"].(map[string]any)["headline"] != "Subscription & payment details" ||
		updated["features"].(map[string]any)["payment_method_update"].(map[string]any)["enabled"] != true {
		t.Fatalf("updated: %v", updated)
	}
	h.ok("POST", "/v1/billing_portal/configurations/"+id, "features[subscription_cancel][enabled]", "true",
		"features[subscription_cancel][cancellation_reason][enabled]", "true",
		"features[subscription_cancel][cancellation_reason][options][0]", "too_expensive", "metadata[ghost]", "1")
	got := h.ok("GET", "/v1/billing_portal/configurations/"+id)
	cancel = got["features"].(map[string]any)["subscription_cancel"].(map[string]any)
	reason := cancel["cancellation_reason"].(map[string]any)
	if cancel["enabled"] != true || cancel["mode"] != "at_period_end" || reason["enabled"] != true ||
		reason["options"].([]any)[0] != "too_expensive" || got["metadata"].(map[string]any)["ghost"] != "1" ||
		got["features"].(map[string]any)["invoice_history"].(map[string]any)["enabled"] != true {
		t.Fatalf("retrieved: %v", got)
	}

	h.fails(404, "resource_missing", "POST", "/v1/billing_portal/configurations/bpc_gone", ghostFeatures...)
	h.fails(400, "parameter_unknown", "POST", "/v1/billing_portal/configurations/"+id, "features[invoice_history][mode]", "x")
	h.fails(400, "parameter_invalid_boolean", "POST", "/v1/billing_portal/configurations/"+id, "features[invoice_history][enabled]", "yes")
	h.fails(400, "", "POST", "/v1/billing_portal/configurations/"+id, "active", "false")
}
