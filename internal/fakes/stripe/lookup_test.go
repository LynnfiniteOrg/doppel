package stripe

import (
	"slices"
	"testing"
)

func TestCustomerEmailFilteringAfterWrites(t *testing.T) {
	h := newConnectHarness(t)
	seller := h.onboarded()
	const email = "one@example.test"
	check := func(response object, more bool, ids ...string) {
		t.Helper()
		var got []string
		for _, item := range response["data"].([]any) {
			got = append(got, str(item.(object), "id"))
		}
		if !slices.Equal(got, ids) || response["has_more"] != more {
			t.Fatalf("customer IDs %v, has_more %v, want %v, %v", got, response["has_more"], ids, more)
		}
	}
	const path = "/v1/customers"
	first := str(h.ok("POST", path, "email", email), "id")
	check(h.ok("GET", path, "email", email), false, first)
	other := str(h.okAs(seller, "POST", path, "email", email), "id")
	last := str(h.ok("POST", path, "email", email), "id")
	check(h.ok("GET", path, "email", email), false, last, first)
	check(h.okAs(seller, "GET", path, "email", email), false, other)
	check(h.ok("GET", path, "email", email, "limit", "1"), true, last)
	check(h.ok("GET", path, "email", email, "starting_after", last), false, first)
	check(h.ok("GET", path, "email", "ONE@example.test"), false)
	h.ok("POST", path+"/"+last, "email", "two@example.test")
	check(h.ok("GET", path, "email", email), false, first)
	check(h.ok("GET", path, "email", "two@example.test"), false, last)
	h.ok("POST", path+"/"+first, "email", "")
	check(h.ok("GET", path, "email", email), false)
	check(h.ok("GET", path, "email", ""), false, last, first)
	h.close()
	reopened := newHarness(t, h.dir)
	check(reopened.ok("GET", path, "email", email), false)
	check(reopened.ok("GET", path, "email", "two@example.test"), false, last)
}
