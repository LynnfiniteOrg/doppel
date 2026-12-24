package stripe

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func (h *harness) callAs(version, method, path string, params ...string) (int, map[string]any) {
	return h.callWith(http.Header{"Stripe-Version": {version}}, method, path, params...)
}

func (h *harness) callWith(header http.Header, method, path string, params ...string) (int, map[string]any) {
	h.t.Helper()
	form := url.Values{}
	for i := 0; i+1 < len(params); i += 2 {
		form.Add(params[i], params[i+1])
	}
	target, body := h.srv.URL+path, io.Reader(nil)
	if method == "POST" {
		body = strings.NewReader(form.Encode())
	} else {
		target += "?" + form.Encode()
	}
	req, _ := http.NewRequest(method, target, body)
	req.Header = header.Clone()
	req.Header.Set("Authorization", "Bearer sk_test_doppel")
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		h.t.Fatal(err)
	}
	return resp.StatusCode, out
}

func (h *harness) recorded(kind string) []record.Call {
	h.t.Helper()
	if !h.act.WaitIdle(5 * time.Second) {
		h.t.Fatal("webhooks were not delivered")
	}
	calls, err := h.f.rec.Load()
	if err != nil {
		h.t.Fatal(err)
	}
	return slices.DeleteFunc(calls, func(c record.Call) bool { return c.Kind != kind })
}

func (h *harness) payAs(version string) record.Call {
	h.t.Helper()
	before := len(h.recorded(record.Webhook))
	if status, body := h.callAs(version, "POST", "/v1/payment_intents", "amount", "500", "currency", "usd", "confirm", "true", "payment_method", "pm_card_visa",
		"return_url", "https://shop.example/done"); status != 200 {
		h.t.Fatalf("payment: %d %v", status, body)
	}
	hooks := h.recorded(record.Webhook)
	if len(hooks) == before {
		h.t.Fatal("no webhook")
	}
	return hooks[len(hooks)-1]
}

func eventVersionOf(c record.Call) string {
	v, _ := c.Request.(map[string]any)["api_version"].(string)
	return v
}

func TestWebhookVersionOrder(t *testing.T) {
	const old, app = "2024-06-20", "2025-03-31.basil"
	for _, c := range []struct{ name, endpoint, setting, saved, want, from string }{
		{"the endpoint's own", "2023-10-16", "2024-04-10", old, "2023-10-16", "endpoint"},
		{"the setting", "", "2024-04-10", old, "2024-04-10", "setting"},
		{"the snapshot's", "", "", old, old, "snapshot"},
		{"the app's", "", "", "", app, "app"},
	} {
		dir := t.TempDir()
		h := newHarness(t, dir)
		if c.saved != "" {
			h.callAs(c.saved, "GET", "/v1/customers")
			h.close()
			h = newHarness(t, dir)
		}
		if err := h.f.SetAPIVersion(c.setting); err != nil {
			t.Fatal(err)
		}
		if c.endpoint != "" {
			_, e := h.callAs(app, "POST", "/v1/webhook_endpoints", "url", "http://x/hook", "enabled_events[0]", "*", "api_version", c.endpoint)
			if e["api_version"] != c.endpoint {
				t.Errorf("%s: endpoint %v", c.name, e)
			}
			h.f.SetWebhookURL(h.app.URL+"/webhooks/stripe", nil)
			for _, e := range h.f.data.Objects {
				if e["object"] == "webhook_endpoint" {
					e[hidden+"secret"] = WebhookSecret
				}
			}
		}
		hook := h.payAs(app)
		if eventVersionOf(hook) != c.want || hook.APIVersion != c.want || hook.APIVersionFrom != c.from {
			t.Errorf("%s: event %q, recorded %q from %q", c.name, eventVersionOf(hook), hook.APIVersion, hook.APIVersionFrom)
		}
	}
}

func TestSavedVersionStays(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, dir)
	h.payAs("2024-06-20")
	h.close()
	for range 2 {
		h = newHarness(t, dir)
		if hook := h.payAs("2026-10-28.endive"); hook.APIVersion != "2024-06-20" {
			t.Errorf("the endpoint moved to %s by itself", hook.APIVersion)
		}
		h.close()
	}
}

func TestStateWithoutVersion(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, dir)
	h.ok("POST", "/v1/customers", "email", "a@example.com")
	h.close()
	b, err := os.ReadFile(filepath.Join(dir, "stripe.json"))
	if err != nil || strings.Contains(string(b), "api_version") {
		t.Fatalf("a call without a version saved one: %s %v", b, err)
	}
	h = newHarness(t, dir)
	h.ok("GET", "/v1/customers")
	call := h.recorded(record.Request)[0]
	if call.APIVersion != unknownStateVersion || len(call.APIVersionWarnings) != 1 || !strings.Contains(call.APIVersionWarnings[0], "without a Stripe-Version") {
		t.Fatalf("version %q, warnings %q", call.APIVersion, call.APIVersionWarnings)
	}
	if hook := h.payAs("2025-03-31.basil"); hook.APIVersion != "2025-03-31.basil" || hook.APIVersionFrom != "app" {
		t.Fatalf("webhook %s from %s", hook.APIVersion, hook.APIVersionFrom)
	}
}

func TestVersionAnswers(t *testing.T) {
	h := newHarness(t, t.TempDir())
	latest := latestVersion().shape
	for _, c := range []struct {
		header, recorded, warning string
		status                    int
	}{
		{"", latest, "without a Stripe-Version", 200},
		{"2024-06-20", "2024-06-20", "", 200},
		{"2027-01-28.endive", "2027-01-28.endive", "newer than this doppel knows", 200},
		{"2027-03-31.fern", "", "", 400},
		{"yesterday", "", "", 400},
	} {
		h.f.data.APIVersion, h.f.data.APIVersions, h.f.versions.seen = "", nil, nil
		status, body := h.callAs(c.header, "GET", "/v1/customers")
		calls := h.recorded(record.Request)
		call := calls[len(calls)-1]
		if status != c.status || call.Status != c.status || call.APIVersion != c.recorded || !strings.Contains(strings.Join(call.APIVersionWarnings, "\n"), c.warning) ||
			(c.warning == "") != (len(call.APIVersionWarnings) == 0) {
			t.Errorf("%q: %d %v, recorded %q %q", c.header, status, body, call.APIVersion, call.APIVersionWarnings)
		}
	}
	if hook := h.payAs("2027-01-28.endive"); eventVersionOf(hook) != "2027-01-28.endive" {
		t.Errorf("a webhook for a newer month: %s", eventVersionOf(hook))
	}
	if err := (&Config{APIVersion: "2027-03-31.fern"}).Check(nil); err == nil || !strings.Contains(err.Error(), "does not support") {
		t.Errorf("config: %v", err)
	}
	if err := (&Config{APIVersion: "2024-06-20"}).Check(nil); err != nil {
		t.Errorf("config: %v", err)
	}
}

func TestTwoVersionsWarn(t *testing.T) {
	warned := func(h *harness, version string) bool {
		h.callAs(version, "GET", "/v1/customers")
		calls := h.recorded(record.Request)
		w := strings.Join(calls[len(calls)-1].APIVersionWarnings, "\n")
		return strings.Contains(w, "2024-06-20 and 2025-03-31.basil")
	}
	dir := t.TempDir()
	h := newHarness(t, dir)
	if warned(h, "2025-03-31.basil") || !warned(h, "2024-06-20") || !warned(h, "2025-03-31.basil") {
		t.Fatal("two versions in one run")
	}
	h.close()
	h = newHarness(t, dir)
	if !warned(h, "2024-06-20") || !warned(h, "") {
		t.Fatal("a snapshot that saw two versions")
	}
	if err := h.f.SetAPIVersion("2024-06-20"); err != nil {
		t.Fatal(err)
	}
	if warned(h, "2025-03-31.basil") || warned(h, "") {
		t.Fatal("warned although the version is set")
	}
}

func TestTwoProgramsWithASavedVersion(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, dir)
	h.callAs("2024-06-20", "GET", "/v1/customers")
	h.close()
	h = newHarness(t, dir)
	warnings := func(version string) string {
		h.callAs(version, "GET", "/v1/customers")
		calls := h.recorded(record.Request)
		return strings.Join(calls[len(calls)-1].APIVersionWarnings, "\n")
	}
	if w := warnings("2025-03-31.basil"); w != "" {
		t.Fatalf("an upgrade isn't a mix: %q", w)
	}
	if w := warnings("2026-10-28.endive"); !strings.Contains(w, "2025-03-31.basil and 2026-10-28.endive") || !strings.Contains(w, "took 2024-06-20") {
		t.Fatalf("two programs: %q", w)
	}
}

func TestSavedVersionIgnoresTheOrder(t *testing.T) {
	for _, order := range [][]string{{"2024-06-20", "2025-03-31.basil"}, {"2025-03-31.basil", "2024-06-20"}} {
		dir := t.TempDir()
		h := newHarness(t, dir)
		for _, v := range append(order, order[0]) {
			if got := eventVersionOf(h.payAs(v)); got != v {
				t.Errorf("a request with %s caused an event with %s", v, got)
			}
		}
		h.close()
		h = newHarness(t, dir)
		if got := eventVersionOf(h.payAs("")); got != "2025-03-31.basil" {
			t.Errorf("seeded with %v, a request without a version gives %s", order, got)
		}
		h.close()
	}
}

func TestBankPageUsesTheConfirmingVersion(t *testing.T) {
	h := newHarness(t, t.TempDir())
	_, pi := h.callAs("2026-10-28.endive", "POST", "/v1/payment_intents", "amount", "5", "currency", "usd", "automatic_payment_methods[enabled]", "true", "automatic_payment_methods[allow_redirects]", "never")
	_, pi = h.callAs("2024-06-20", "POST", "/v1/payment_intents/"+pi["id"].(string)+"/confirm", "payment_method", "pm_card_authenticationRequired")
	h.callAs("2026-10-28.endive", "GET", "/v1/customers")
	h.visit(field(pi, "next_action", "use_stripe_sdk", "stripe_js").(string))
	hooks := h.recorded(record.Webhook)
	if last := hooks[len(hooks)-1]; last.Request.(map[string]any)["type"] != "payment_intent.succeeded" || eventVersionOf(last) != "2024-06-20" {
		t.Fatalf("finishing 3D Secure: %s, want the version that started it", eventVersionOf(last))
	}
}

func TestTwoProgramsStartingTogether(t *testing.T) {
	versions := map[int64]string{501: "2024-06-20", 502: "2026-10-28.endive"}
	for range 100 {
		h := newHarness(t, t.TempDir())
		start := make(chan struct{})
		var programs sync.WaitGroup
		for amount, version := range versions {
			programs.Go(func() {
				<-start
				h.callAs(version, "POST", "/v1/payment_intents", "amount", fmt.Sprint(amount), "currency", "usd", "confirm", "true",
					"payment_method", "pm_card_visa", "return_url", "https://shop.example/done")
			})
		}
		close(start)
		programs.Wait()
		hooks := h.recorded(record.Webhook)
		if len(hooks) != 2 {
			t.Fatalf("%d webhooks", len(hooks))
		}
		for _, hook := range hooks {
			amount := jsonInt(hook.Request.(map[string]any)["data"].(map[string]any)["object"].(map[string]any)["amount"])
			if eventVersionOf(hook) != versions[amount] {
				t.Fatalf("the program on %s got a webhook in %s", versions[amount], eventVersionOf(hook))
			}
		}
		h.close()
	}
}

func TestHostedPagesUseTheirSessionsVersion(t *testing.T) {
	h := newHarness(t, t.TempDir())
	_, price := h.callAs("2026-10-28.endive", "POST", "/v1/prices", "currency", "usd", "unit_amount", "500", "recurring[interval]", "month", "product_data[name]", "Plus")
	_, session := h.callAs("2024-06-20", "POST", "/v1/checkout/sessions", "mode", "subscription", "success_url", "http://x",
		"line_items[0][price]", price["id"].(string), "line_items[0][quantity]", "1")
	h.callAs("2026-10-28.endive", "GET", "/v1/customers")
	if status, body := h.visit(session["url"].(string)); status != 303 {
		t.Fatalf("checkout: %d %s", status, body)
	}
	hooks := h.recorded(record.Webhook)
	if len(hooks) < 4 {
		t.Fatalf("%d webhooks", len(hooks))
	}
	for _, hook := range hooks {
		if eventVersionOf(hook) != "2024-06-20" {
			t.Errorf("%v has version %s", hook.Request.(map[string]any)["type"], eventVersionOf(hook))
		}
	}
}

func testChange(t *testing.T) {
	was := changes
	t.Cleanup(func() { changes = was })
	changes = []change{{since: "2025-03-31.basil", object: "customer", down: func(_ *Fake, out, stored object) {
		out["full_name"] = stored["name"]
		delete(out, "name")
	}}}
}

func TestOneObjectInTwoShapes(t *testing.T) {
	testChange(t)
	const old, now = "2025-02-24.acacia", "2025-03-31.basil"
	h := newHarness(t, t.TempDir())
	_, c := h.callAs(now, "POST", "/v1/customers", "name", "Ada")
	id := c["id"].(string)
	last := func() record.Call {
		calls := h.recorded(record.Request)
		return calls[len(calls)-1]
	}
	if c["name"] != "Ada" || c["full_name"] != nil || last().Newest != nil {
		t.Fatalf("new shape: %v, newest %v", c, last().Newest)
	}
	_, c = h.callAs(old, "GET", "/v1/customers/"+id)
	newest, _ := last().Newest.(map[string]any)
	if c["full_name"] != "Ada" || newest["name"] != "Ada" || newest["full_name"] != nil {
		t.Fatalf("old shape: %v, newest %v", c, newest)
	}
	if _, ok := c["name"]; ok {
		t.Fatalf("old shape kept the new field: %v", c)
	}
	_, l := h.callAs(old, "GET", "/v1/customers")
	if l["data"].([]any)[0].(map[string]any)["full_name"] != "Ada" {
		t.Fatalf("list: %v", l)
	}
	_, pi := h.callAs(old, "POST", "/v1/payment_intents", "amount", "5", "currency", "usd", "customer", id, "expand[]", "customer")
	if pi["customer"].(map[string]any)["full_name"] != "Ada" || last().Newest.(map[string]any)["customer"].(map[string]any)["name"] != "Ada" {
		t.Fatalf("expanded: %v", pi)
	}
	replay := http.Header{"Idempotency-Key": {"k"}, "Stripe-Version": {old}}
	_, first := h.callWith(replay, "POST", "/v1/customers", "name", "Bo")
	replay.Set("Stripe-Version", now)
	_, second := h.callWith(replay, "POST", "/v1/customers", "name", "Bo")
	if first["full_name"] != "Bo" || second["full_name"] != "Bo" || last().Newest.(map[string]any)["name"] != "Bo" {
		t.Fatalf("replay: %v then %v", first, second)
	}
}

func TestPreviousAttributesPerVersion(t *testing.T) {
	was := changes
	t.Cleanup(func() { changes = was })
	changes = []change{{since: "2025-03-31.basil", object: "account", down: func(_ *Fake, out, stored object) {
		out["mail"] = stored["email"]
		delete(out, "email")
	}}}
	h := newHarness(t, t.TempDir())
	if err := h.f.SetAPIVersion("2024-06-20"); err != nil {
		t.Fatal(err)
	}
	h.f.SetConnectWebhookURL(h.app.URL + "/webhooks/connect")
	_, a := h.callAs("2025-03-31.basil", "POST", "/v1/accounts", "type", "express", "email", "a@example.com")
	h.callAs("2025-03-31.basil", "POST", "/v1/accounts/"+a["id"].(string), "email", "b@example.com")
	hooks := h.recorded(record.Webhook)
	if len(hooks) == 0 {
		t.Fatal("no webhook")
	}
	hook := hooks[len(hooks)-1]
	data := func(body any) (object, object) {
		d := body.(map[string]any)["data"].(map[string]any)
		return d["object"].(map[string]any), d["previous_attributes"].(map[string]any)
	}
	obj, prev := data(hook.Request)
	if obj["mail"] != "b@example.com" || prev["mail"] != "a@example.com" || prev["email"] != nil {
		t.Fatalf("sent %v, previous %v", obj["mail"], prev)
	}
	obj, prev = data(hook.Newest)
	if obj["email"] != "b@example.com" || prev["email"] != "a@example.com" || hook.Newest.(map[string]any)["api_version"] != latestVersion().shape {
		t.Fatalf("newest %v, previous %v", obj["email"], prev)
	}
}

func TestDeclinedPaymentHidesTheAccount(t *testing.T) {
	h := newHarness(t, t.TempDir())
	_, a := h.callAs("", "POST", "/v1/accounts", "type", "express")
	status, body := h.callWith(http.Header{"Stripe-Account": {a["id"].(string)}}, "POST", "/v1/payment_intents", "amount", "500", "currency", "usd", "confirm", "true",
		"payment_method", "pm_card_chargeDeclined", "return_url", "https://shop.example/done")
	b, _ := json.Marshal(body)
	if status != 402 || strings.Contains(string(b), hidden) || body["error"].(map[string]any)["payment_intent"] == nil {
		t.Fatalf("%d %s", status, b)
	}
}

func TestCouponOnASubscriptionHidesTheFakesFields(t *testing.T) {
	h := newHarness(t, t.TempDir())
	_, plus := h.seedPlans()
	const version = "2024-06-20"
	_, coupon := h.callAs(version, "POST", "/v1/coupons", "percent_off", "50", "duration", "forever")
	_, customer := h.callAs(version, "POST", "/v1/customers")
	_, sub := h.callAs(version, "POST", "/v1/subscriptions", "customer", customer["id"].(string), "items[0][price]", plus["id"].(string), "default_payment_method", "pm_card_visa")
	path := "/v1/subscriptions/" + sub["id"].(string)
	for _, method := range []string{"POST", "GET"} {
		var params []string
		if method == "POST" {
			params = []string{"coupon", coupon["id"].(string)}
		}
		status, out := h.callAs(version, method, path, params...)
		if status != 200 || !strings.Contains(string(mustJSON(out)), coupon["id"].(string)) {
			t.Fatalf("%s: %d %v", method, status, out)
		}
	}
}

func TestDeclinedPaymentRecordsItsNewestShape(t *testing.T) {
	was := changes
	t.Cleanup(func() { changes = was })
	changes = []change{{since: "2025-03-31.basil", object: "payment_intent", down: func(_ *Fake, out, _ object) { out["old_field"] = true }}}
	h := newHarness(t, t.TempDir())
	status, body := h.callAs("2024-06-20", "POST", "/v1/payment_intents", "amount", "5", "currency", "usd", "confirm", "true",
		"payment_method", "pm_card_visa_chargeDeclined", "return_url", "https://shop.example/done")
	calls := h.recorded(record.Request)
	newest, _ := calls[len(calls)-1].Newest.(map[string]any)
	if status != 402 || field(body, "error", "payment_intent", "old_field") != true || newest == nil {
		t.Fatalf("%d %v, newest %v", status, body, newest)
	}
	pi := field(newest, "error", "payment_intent").(map[string]any)
	if _, old := pi["old_field"]; old || pi["id"] == nil {
		t.Fatalf("the newest shape: %v", pi)
	}
}

func TestHiddenFieldsAreRemovedAtEveryDepth(t *testing.T) {
	inner := func() map[string]any { return map[string]any{hidden + "x": 1, "id": "a"} }
	got := string(mustJSON(visible(map[string]any{hidden + "x": 1, "list": []any{inner(), []any{inner()}}, "one": map[string]any{"two": inner()}})))
	if want := `{"list":[{"id":"a"},[{"id":"a"}]],"one":{"two":{"id":"a"}}}`; got != want {
		t.Fatalf("%s, want %s", got, want)
	}
}
