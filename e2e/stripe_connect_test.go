package e2e

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func connectTrace(t *testing.T, r runOut) []string {
	t.Helper()
	var out []string
	for _, c := range serviceCalls(t, filepath.Join(r.Dir, "calls.jsonl"), "stripe") {
		if c.Kind == record.Webhook {
			e := c.Request.(map[string]any)
			line := "webhook " + e["type"].(string)
			if a, ok := e["account"].(string); ok {
				line += " " + a
			}
			out = append(out, line+" "+c.Path+" "+strconv.Itoa(c.Status))
			continue
		}
		line := c.Method + " " + c.Path + " " + strconv.Itoa(c.Status)
		if a, ok := c.Headers["stripe-account"].(string); ok {
			line += " as " + a
		}
		out = append(out, line)
	}
	return out
}

func TestStripeConnectMarketplace(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.marketplace.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "marketplace", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")

	const acct = "acct_doppel00000000000001"
	for _, r := range []runOut{a, other} {
		if len(r.Blocked) > 0 {
			t.Fatalf("fork %s: blocked %v", r.Fork, r.Blocked)
		}
		trace := strings.Join(connectTrace(t, r), "\n")
		for _, w := range []string{
			strings.Join([]string{
				"POST /v1/accounts 200",
				"POST /v1/account_links 200",
				"GET /connect/setup/acctlink_doppel00000000000001 303",
				"webhook account.updated " + acct + " /webhooks/connect 200",
				"GET /v1/accounts/" + acct + " 200",
			}, "\n"),
			strings.Join([]string{
				"POST /v1/checkout/sessions 200",
				"GET /checkout/cs_doppel00000000000001 303",
				"webhook transfer.created /webhooks/stripe 200",
				"webhook application_fee.created /webhooks/stripe 200",
				"webhook checkout.session.completed /webhooks/stripe 200",
				"GET /v1/checkout/sessions/cs_doppel00000000000001 200",
			}, "\n"),
			"GET /v1/balance 200 as " + acct,
		} {
			if !strings.Contains(trace, w) {
				t.Fatalf("fork %s: Stripe calls\n%s\nlack\n%s", r.Fork, trace, w)
			}
		}
		if !strings.Contains(r.Output, `{"id":1,"charges_enabled":true,"due":[]}`) ||
			!strings.Contains(r.Output, `{"id":1,"status":"paid","fee":450,"transfer":"tr_doppel00000000000001"}`) ||
			!strings.Contains(r.Output, `"available":[{"amount":4050,"currency":"usd"`) {
			t.Fatalf("fork %s output:\n%s", r.Fork, r.Output)
		}
	}
	for _, table := range e.dump(filepath.Join(e.store, "forks", a.Fork, "state")) {
		if table.Name != "events" {
			continue
		}
		var got []string
		for _, row := range table.Rows {
			account := ""
			if row["account"] != nil {
				account = " " + fmt.Sprint(row["account"])
			}
			got = append(got, fmt.Sprint(row["endpoint"])+" "+fmt.Sprint(row["type"])+account)
		}
		want := "connect account.updated " + acct + ", platform transfer.created, platform application_fee.created, platform checkout.session.completed"
		if strings.Join(got, ", ") != want {
			t.Fatalf("events: %v, want %s", got, want)
		}
	}
	if d := e.diff(a.Fork, other.Fork); !d.Equal {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}

	changed := fixtureApp(t, "marketplace", "marketplace/server.mjs", `const FEE_PERCENT = 10;`, `const FEE_PERCENT = 12;`)
	c := e.run(e.fork("base", "c").Name, changed)
	d := e.diff(a.Fork, c.Fork)
	if d.Equal || len(d.Calls) == 0 || len(d.Database) == 0 || len(d.Responses) == 0 {
		t.Fatalf("a different fee must show in the diff: %+v", d)
	}
	report, _ := e.doppel("diff", a.Fork, c.Fork)
	for _, w := range []string{"application_fee_amount", "540", "3960"} {
		if !strings.Contains(string(report), w) {
			t.Fatalf("the diff lacks %q:\n%s", w, report)
		}
	}
}
