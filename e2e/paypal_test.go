package e2e

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func paypalTrace(t *testing.T, r runOut) []string {
	t.Helper()
	var out []string
	for _, c := range serviceCalls(t, filepath.Join(r.Dir, "calls.jsonl"), "paypal") {
		if c.Kind == record.Webhook {
			out = append(out, "webhook "+c.Request.(map[string]any)["event_type"].(string)+" "+c.Path+" "+strconv.Itoa(c.Status))
		} else {
			out = append(out, c.Method+" "+c.Path+" "+strconv.Itoa(c.Status))
		}
	}
	return out
}

func TestPayPal(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.paypal.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "paypal", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")

	for _, r := range []runOut{a, other} {
		if len(r.Blocked) > 0 {
			t.Fatalf("fork %s: blocked %v", r.Fork, r.Blocked)
		}
		trace := strings.Join(paypalTrace(t, r), "\n")
		for _, w := range []string{
			strings.Join([]string{
				"POST /v1/oauth2/token 200",
				"POST /v2/checkout/orders 201",
				"GET /checkoutnow 302",
				"POST /v1/notifications/verify-webhook-signature 200",
				"webhook CHECKOUT.ORDER.APPROVED /webhooks/paypal 200",
				"POST /v2/checkout/orders/ODOPPEL0000000001/capture 201",
			}, "\n"),
			strings.Join([]string{
				"POST /v2/payments/captures/CDOPPEL0000000001/refund 201",
				"GET /v2/payments/refunds/RDOPPEL0000000001 200",
			}, "\n"),
			"webhook PAYMENT.CAPTURE.COMPLETED /webhooks/paypal 200",
			"webhook PAYMENT.CAPTURE.REFUNDED /webhooks/paypal 200",
			"webhook PAYMENT.CAPTURE.REFUNDED /webhooks/paypal-refunds 200",
			"GET /checkoutnow/cancel 302",
			"POST /v2/checkout/orders/ODOPPEL0000000003/capture 422",
		} {
			if !strings.Contains(trace, w) {
				t.Fatalf("fork %s: PayPal calls\n%s\nlack\n%s", r.Fork, trace, w)
			}
		}
		if !strings.Contains(r.Output, `{"id":1,"status":"COMPLETED","net":"173.23"}`) ||
			!strings.Contains(r.Output, `"refunded":"60.00"`) ||
			!strings.Contains(r.Output, `{"cancelled":"ODOPPEL0000000002"}`) ||
			!strings.Contains(r.Output, `{"id":3,"status":"INSTRUMENT_DECLINED"}`) {
			t.Fatalf("fork %s output:\n%s", r.Fork, r.Output)
		}
	}
	for _, table := range e.dump(filepath.Join(e.store, "forks", a.Fork, "state")) {
		if table.Name != "events" {
			continue
		}
		if len(table.Rows) != 5 {
			t.Fatalf("events: %v", table.Rows)
		}
		for _, row := range table.Rows {
			if row["verified"] != "SUCCESS" {
				t.Fatalf("events: %v", table.Rows)
			}
		}
	}
	if d := e.diff(a.Fork, other.Fork); !d.Equal {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}

	changed := fixtureApp(t, "paypal", "paypal/server.mjs", `const NIGHTLY = "60.00";`, `const NIGHTLY = "65.00";`)
	c := e.run(e.fork("base", "c").Name, changed)
	d := e.diff(a.Fork, c.Fork)
	if d.Equal || len(d.Calls) == 0 || len(d.Database) == 0 || len(d.Responses) == 0 {
		t.Fatalf("a different price must show in the diff: %+v", d)
	}
	report, _ := e.doppel("diff", a.Fork, c.Fork)
	for _, w := range []string{"195.00", "180.00", "PAYMENT.CAPTURE.REFUNDED"} {
		if !strings.Contains(string(report), w) {
			t.Fatalf("the diff lacks %q:\n%s", w, report)
		}
	}
}
