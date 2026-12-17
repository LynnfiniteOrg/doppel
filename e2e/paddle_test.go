package e2e

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func paddleTrace(t *testing.T, r runOut) []string {
	t.Helper()
	var out []string
	for _, c := range serviceCalls(t, filepath.Join(r.Dir, "calls.jsonl"), "paddle") {
		if c.Kind == record.Webhook {
			out = append(out, "webhook "+c.Request.(map[string]any)["event_type"].(string)+" "+c.Path+" "+strconv.Itoa(c.Status))
		} else {
			out = append(out, c.Method+" "+c.Path+" "+strconv.Itoa(c.Status))
		}
	}
	return out
}

func TestPaddle(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.paddle.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "paddle", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")

	for _, r := range []runOut{a, other} {
		if len(r.Blocked) > 0 {
			t.Fatalf("fork %s: blocked %v", r.Fork, r.Blocked)
		}
		steps := paddleTrace(t, r)
		trace := strings.Join(steps, "\n")
		for _, w := range []string{
			strings.Join([]string{
				"POST /transactions 201",
				"webhook transaction.created /webhooks/paddle 200",
				"POST /_doppel/checkout/txn_01doppel000000000000000001 200",
				"webhook customer.created /webhooks/paddle 200",
				"webhook address.created /webhooks/paddle 200",
				"webhook transaction.updated /webhooks/paddle 200",
				"webhook transaction.ready /webhooks/paddle 200",
				"webhook transaction.paid /webhooks/paddle 200",
				"webhook subscription.created /webhooks/paddle 200",
				"webhook subscription.created /webhooks/paddle-subscriptions 200",
				"webhook subscription.activated /webhooks/paddle 200",
				"webhook transaction.updated /webhooks/paddle 200",
				"webhook transaction.completed /webhooks/paddle 200",
			}, "\n"),
			strings.Join([]string{
				"PATCH /subscriptions/sub_01doppel000000000000000001 200",
				"webhook subscription.updated /webhooks/paddle 200",
				"webhook subscription.updated /webhooks/paddle-subscriptions 200",
				"webhook transaction.created /webhooks/paddle 200",
				"webhook transaction.paid /webhooks/paddle 200",
				"webhook transaction.completed /webhooks/paddle 200",
			}, "\n"),
			"POST /adjustments 201\nwebhook adjustment.created /webhooks/paddle 200\nwebhook adjustment.updated /webhooks/paddle 200",
			"POST /subscriptions/sub_01doppel000000000000000001/cancel 200",
			"POST /_doppel/checkout/txn_01doppel000000000000000003 200\nwebhook customer.created /webhooks/paddle 200",
			"webhook transaction.payment_failed /webhooks/paddle 200",
		} {
			if !strings.Contains(trace, w) {
				t.Fatalf("fork %s: Paddle calls\n%s\nlack\n%s", r.Fork, trace, w)
			}
		}
		for _, s := range steps {
			if strings.HasPrefix(s, "webhook ") && !strings.HasSuffix(s, " 200") {
				t.Fatalf("fork %s: the app refused a webhook: %s", r.Fork, s)
			}
		}
		for _, w := range []string{
			`"total":"8600"`, `{"seats":5}`, `"total":"300","status":"pending_approval"`, `{"scheduled":"cancel","at":"`,
			`"email":"ada@example.com","customer_id":"ctm_01doppel000000000000000001","subscription_id":"sub_01doppel000000000000000001","status":"active","seats":5,"scheduled":"cancel","refunded":"300"`,
			`"email":"bob@example.com","customer_id":null,"subscription_id":null,"status":"payment_failed"`,
			`"email":"bob@example.com","customer_id":"ctm_01doppel000000000000000002","subscription_id":"sub_01doppel000000000000000002","status":"active"`,
		} {
			if !strings.Contains(r.Output, w) {
				t.Fatalf("fork %s output lacks %s:\n%s", r.Fork, w, r.Output)
			}
		}
	}
	for _, table := range e.dump(filepath.Join(e.store, "forks", a.Fork, "state")) {
		if table.Name != "payments" {
			continue
		}
		var got []string
		for _, row := range table.Rows {
			got = append(got, fmt.Sprintf("%v %v %v", row["origin"], row["total"], row["earnings"]))
		}
		if strings.Join(got, ", ") != "api 8600 8120, subscription_update 2400 2230, api 6200 5840" {
			t.Fatalf("payments: %v", got)
		}
	}
	if d := e.diff(a.Fork, other.Fork); !d.Equal {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}

	changed := fixtureApp(t, "paddle", "paddle/server.mjs", `const REFUND = "300";`, `const REFUND = "350";`)
	c := e.run(e.fork("base", "c").Name, changed)
	d := e.diff(a.Fork, c.Fork)
	if d.Equal || len(d.Calls) == 0 || len(d.Database) == 0 || len(d.Responses) == 0 {
		t.Fatalf("a different refund must show in the diff: %+v", d)
	}
	report, _ := e.doppel("diff", a.Fork, c.Fork)
	for _, w := range []string{"350", "adjustment.created"} {
		if !strings.Contains(string(report), w) {
			t.Fatalf("the diff lacks %q:\n%s", w, report)
		}
	}
}
