package e2e

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func stripeTrace(t *testing.T, r runOut) []string {
	t.Helper()
	var out []string
	for _, c := range serviceCalls(t, filepath.Join(r.Dir, "calls.jsonl"), "stripe") {
		if c.Kind == record.Webhook {
			out = append(out, "webhook "+c.Request.(map[string]any)["type"].(string)+" "+strconv.Itoa(c.Status))
		} else {
			out = append(out, c.Method+" "+c.Path+" "+strconv.Itoa(c.Status))
		}
	}
	return out
}

func TestStripeBilling(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.billing.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "billing", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")

	for _, r := range []runOut{a, other} {
		trace := strings.Join(stripeTrace(t, r), "\n")
		want := strings.Join([]string{
			"POST /v1/checkout/sessions 200",
			"GET /checkout/cs_doppel00000000000001 303",
			"webhook payment_intent.succeeded 200",
			"webhook customer.subscription.created 200",
			"webhook invoice.paid 200",
			"webhook invoice.payment_succeeded 200",
			"webhook checkout.session.completed 200",
			"GET /v1/checkout/sessions/cs_doppel00000000000001 200",
			"GET /v1/subscriptions/sub_doppel00000000000001 200",
		}, "\n")
		if !strings.Contains(trace, want) {
			t.Fatalf("fork %s: Stripe calls\n%s\nlack\n%s", r.Fork, trace, want)
		}
		for _, w := range []string{
			"GET /checkout/cs_doppel00000000000002/cancel 303",
			"GET /checkout/cs_doppel00000000000003 303",
			"POST /v1/subscriptions/sub_doppel00000000000002 200\nwebhook customer.subscription.updated 200",
			"POST /v1/billing_portal/configurations 200\nPOST /v1/billing_portal/sessions 200\nGET /billing_portal/bps_doppel00000000000001 303",
			"DELETE /v1/subscriptions/sub_doppel00000000000002 200\nwebhook customer.subscription.deleted 200",
		} {
			if !strings.Contains(trace, w) {
				t.Fatalf("fork %s: Stripe calls\n%s\nlack\n%s", r.Fork, trace, w)
			}
		}
		if !strings.Contains(r.Output, `GET /users/2/invoices [{"id":"in_doppel00000000000002","amount_paid":0,"status":"paid"}]`) {
			t.Fatalf("fork %s output:\n%s", r.Fork, r.Output)
		}
		if !strings.Contains(r.Output, `{"plan":"Plus","status":"active","card":"4242"}`) ||
			!strings.Contains(r.Output, `{"plan":"Base","status":"trialing","card":"4242"}`) {
			t.Fatalf("fork %s output:\n%s", r.Fork, r.Output)
		}
	}
	tables := map[string]int{}
	for _, table := range e.dump(filepath.Join(e.store, "forks", a.Fork, "state")) {
		tables[table.Name] = len(table.Rows)
		if table.Name == "users" {
			for _, row := range table.Rows {
				if row["status"] == nil || row["plan"] == nil {
					t.Fatalf("users: %v", table.Rows)
				}
			}
		}
	}
	if tables["users"] != 2 || tables["subscriptions"] != 2 || tables["invoices"] != 2 || tables["events"] < 12 {
		t.Fatalf("tables: %v", tables)
	}
	if d := e.diff(a.Fork, other.Fork); !d.Equal {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}

	changed := fixtureApp(t, "billing", "billing/server.mjs", `plus: "plus_monthly"`, `plus: "base_monthly"`)
	c := e.run(e.fork("base", "c").Name, changed)
	d := e.diff(a.Fork, c.Fork)
	if d.Equal || len(d.Calls) == 0 || len(d.Database) == 0 || len(d.Responses) == 0 {
		t.Fatalf("a different plan must show in the diff: %+v", d)
	}
	report, _ := e.doppel("diff", a.Fork, c.Fork)
	for _, w := range []string{"price_doppel00000000000002", "trialing", "customer.subscription.updated"} {
		if !strings.Contains(string(report), w) {
			t.Fatalf("the diff lacks %q:\n%s", w, report)
		}
	}
}

func TestStripeVersionUpgrade(t *testing.T) {
	t.Parallel()
	e := &env{t: t, b: backend{"sqlite", "doppel.billing.json"}, app: fixtureApp(t, "billing", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	upgraded := func(options string) string {
		return fixtureApp(t, "billing", "billing/server.mjs", "const stripe = stripeClient();", "const stripe = stripeClient("+options+");")
	}
	const note = "Stripe API version: "
	for _, format := range []string{"--json", "--format=markdown", "--format=text"} {
		text, code := e.checkText("--code", upgraded(`{ apiVersion: "2025-09-30.clover" }`), format)
		if code != 0 || !strings.Contains(text, note) || !strings.Contains(text, "before, 2025-09-30.clover after") {
			t.Fatalf("%s: exit %d\n%s", format, code, text)
		}
	}
	if out, code := e.checkText("--code", upgraded(""), "--format=text"); code != 0 || strings.Contains(out, note) {
		t.Fatalf("the same version: exit %d\n%s", code, out)
	}
	edited := func(edits ...string) string {
		app := upgraded("")
		server := filepath.Join(app, "billing", "server.mjs")
		b, err := os.ReadFile(server)
		if err != nil {
			t.Fatal(err)
		}
		text := string(b)
		for i := 0; i < len(edits); i += 2 {
			if !strings.Contains(text, edits[i]) {
				t.Fatalf("server.mjs no longer contains %q", edits[i])
			}
			text = strings.Replace(text, edits[i], edits[i+1], 1)
		}
		if err := os.WriteFile(server, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return app
	}
	old := []string{"stripeClient();", `stripeClient({ apiVersion: "2025-09-30.clover" });`}
	bug := edited(append(old, `plus: "plus_monthly"`, `plus: "base_monthly"`)...)
	if out, code := e.checkText("--code", bug, "--format=text"); code != 1 || !strings.Contains(out, note) {
		t.Fatalf("an upgrade with a bug: exit %d\n%s", code, out)
	}
	reads := []string{"return { plan: price.product.name,", "return { ends: subscription.current_period_end ?? null, plan: price.product.name,"}
	older := []string{"stripeClient();", `stripeClient({ apiVersion: "2024-06-20" });`}
	e.app = edited(append(older, reads...)...)
	out, code := e.checkText("--code", edited(reads...), "--format=text", "--allow-stale")
	if code != 1 || !strings.Contains(out, "ends") || !strings.Contains(out, "2024-06-20 before") {
		t.Fatalf("an upgrade that loses the end of the period: exit %d\n%s", code, out)
	}
}

func TestStripeRequestChangesAreReported(t *testing.T) {
	t.Parallel()
	app := func(sent string) string {
		dir := fixtureApp(t, "billing", "billing/server.mjs", "const stripe = stripeClient();", `const stripe = stripeClient({ apiVersion: "2025-12-15.clover" });`)
		server := filepath.Join(dir, "billing", "server.mjs")
		b, err := os.ReadFile(server)
		if err != nil {
			t.Fatal(err)
		}
		const before = "allow_promotion_codes: true,"
		if strings.Count(string(b), before) != 1 {
			t.Fatalf("server.mjs has no single %q", before)
		}
		if err := os.WriteFile(server, []byte(strings.Replace(string(b), before, before+" "+sent, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	base := app(`ui_mode: "hosted",`)
	e := &env{t: t, b: backend{"sqlite", "doppel.billing.json"}, app: base, store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	if out, code := e.checkText("--code", base, "--format=text"); code != 0 {
		t.Fatalf("the same request: exit %d\n%s", code, out)
	}
	if out, code := e.checkText("--code", app(`ui_mode: "hosted_page",`), "--format=text"); code != 1 || !strings.Contains(out, "ui_mode") || !strings.Contains(out, "hosted_page") {
		t.Fatalf("hosted to hosted_page: exit %d\n%s", code, out)
	}
}

func TestStripeBillingLegacy(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.legacy.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "billing", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")

	for _, r := range []runOut{a, other} {
		trace := strings.Join(stripeTrace(t, r), "\n")
		for _, w := range []string{
			strings.Join([]string{
				"POST /v1/checkout/sessions 200",
				"GET /checkout/cs_doppel00000000000001 303",
				"webhook customer.subscription.created 200",
				"webhook payment_intent.succeeded 200",
				"webhook invoice.paid 200",
				"webhook invoice.payment_succeeded 200",
				"GET /v1/customers/cus_doppel00000000000001 200",
				"webhook checkout.session.completed 200",
				"GET /v1/checkout/sessions/cs_doppel00000000000001 200",
			}, "\n"),
			"GET /checkout/cs_doppel00000000000003 303\nwebhook setup_intent.succeeded 200\nGET /v1/setup_intents/seti_doppel00000000000001 200",
			"POST /v1/payment_methods/pm_doppel00000000000003/attach 200\nPOST /v1/subscriptions/sub_doppel00000000000001 200",
		} {
			if !strings.Contains(trace, w) {
				t.Fatalf("fork %s: Stripe calls\n%s\nlack\n%s", r.Fork, trace, w)
			}
		}
		for _, w := range []string{
			`{"email":"ada@example.com","status":"active","trial_end":null,"card":"4242","attribution":"/pricing/"}`,
			`{"email":"bob@example.com","status":"trialing","trial_end":1768813205,"card":"4242","attribution":"/pricing/"}`,
			`"card":"visa 4242 (pm_doppel00000000000003)"`,
		} {
			if !strings.Contains(r.Output, w) {
				t.Fatalf("fork %s output lacks %s:\n%s", r.Fork, w, r.Output)
			}
		}
	}
	if d := e.diff(a.Fork, other.Fork); !d.Equal {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}

	changed := fixtureApp(t, "billing", "billing/legacy.mjs", "const TRIAL_DAYS = 14;", "const TRIAL_DAYS = 21;")
	c := e.run(e.fork("base", "c").Name, changed)
	d := e.diff(a.Fork, c.Fork)
	if d.Equal || len(d.Calls) == 0 || len(d.Database) == 0 || len(d.Responses) == 0 {
		t.Fatalf("a different trial must show in the diff: %+v", d)
	}
	report, _ := e.doppel("diff", a.Fork, c.Fork)
	for _, w := range []string{"trial_period_days", "1769418005"} {
		if !strings.Contains(string(report), w) {
			t.Fatalf("the diff lacks %q:\n%s", w, report)
		}
	}
}

func TestStripeIdempotencyKeysAcrossPrograms(t *testing.T) {
	t.Parallel()
	e := &env{t: t, b: backend{"sqlite", "doppel.keys.json"}, app: fixtureApp(t, "billing", "", "", ""),
		store: filepath.Join(t.TempDir(), "store")}
	s := e.snapshot("base")
	log, err := os.ReadFile(filepath.Join(s.Path, "logs", "seed-0.log"))
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{}
	for _, line := range strings.Split(string(log), "\n") {
		if f := strings.Fields(line); len(f) == 3 && f[0] == "KEY" {
			keys[f[1]] = f[2]
		}
	}
	if keys["products"] == "" || keys["payment_intents"] == "" {
		t.Fatalf("seed log: %s", log)
	}
	if keys["products"] == keys["payment_intents"] {
		t.Fatalf("both programs sent the automatic key %s", keys["products"])
	}
	var got []string
	for _, c := range serviceCalls(t, filepath.Join(s.Path, "logs", "calls.jsonl"), "stripe") {
		got = append(got, c.Method+" "+c.Path+" "+strconv.Itoa(c.Status))
	}
	trace := strings.Join(got, "\n")
	if !strings.Contains(trace, "POST /v1/products 200\nPOST /v1/payment_intents 200") {
		t.Fatalf("the seed's Stripe calls:\n%s", trace)
	}
}

func TestStripeBillingWebhookEndpoint(t *testing.T) {
	t.Parallel()
	e := &env{t: t, b: backend{"sqlite", "doppel.endpoint.json"}, app: fixtureApp(t, "billing", "", "", ""),
		store: filepath.Join(t.TempDir(), "store")}
	s := e.snapshot("base")
	var build []string
	for _, c := range serviceCalls(t, filepath.Join(s.Path, "logs", "calls.jsonl"), "stripe") {
		build = append(build, c.Method+" "+c.Path+" "+strconv.Itoa(c.Status))
	}
	if !strings.Contains(strings.Join(build, "\n"), "POST /v1/webhook_endpoints 200") {
		t.Fatalf("the snapshot build's Stripe calls:\n%s", strings.Join(build, "\n"))
	}
	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")
	for _, r := range []runOut{a, other} {
		trace := strings.Join(stripeTrace(t, r), "\n")
		for _, w := range []string{
			"POST /v1/webhook_endpoints/we_doppel00000000000001 200",
			strings.Join([]string{
				"GET /checkout/cs_doppel00000000000001 303",
				"webhook customer.subscription.created 200",
				"webhook invoice.payment_succeeded 200",
				"GET /v1/customers/cus_doppel00000000000001 200",
				"webhook checkout.session.completed 200",
			}, "\n"),
		} {
			if !strings.Contains(trace, w) {
				t.Fatalf("fork %s: Stripe calls\n%s\nlack\n%s", r.Fork, trace, w)
			}
		}
		for _, absent := range []string{"webhook payment_intent.succeeded", "webhook invoice.paid", "webhook setup_intent.succeeded", " 400"} {
			if strings.Contains(trace, absent) {
				t.Fatalf("fork %s: Stripe calls\n%s\nhave %q", r.Fork, trace, absent)
			}
		}
		if !strings.Contains(r.Output, `{"email":"ada@example.com","status":"active","trial_end":null,"card":"4242","attribution":"/pricing/"}`) {
			t.Fatalf("fork %s output:\n%s", r.Fork, r.Output)
		}
	}
	if d := e.diff(a.Fork, other.Fork); !d.Equal {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}
	changed := fixtureApp(t, "billing", "billing/legacy.mjs", `"customer.subscription.deleted", "customer.subscription.updated", "customer.subscription.created",`,
		`"customer.subscription.deleted", "customer.subscription.updated",`)
	c := e.run(e.fork("base", "c").Name, changed)
	if d := e.diff(a.Fork, c.Fork); d.Equal || len(d.Calls) == 0 {
		t.Fatalf("an event no longer enabled must show in the diff: %+v", d)
	}
	report, _ := e.doppel("diff", a.Fork, c.Fork)
	if !strings.Contains(string(report), "customer.subscription.created") {
		t.Fatalf("the diff lacks the missing event:\n%s", report)
	}
}

// The official SDK gives each POST an Idempotency-Key. A version whose own HTTP client drops it sends the same calls
// otherwise, and could charge twice after a retry.
func TestStripeLostIdempotencyKey(t *testing.T) {
	t.Parallel()
	e := &env{t: t, b: backend{"sqlite", "doppel.billing.json"}, app: fixtureApp(t, "billing", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	client := `httpClient: Stripe.createFetchHttpClient((url, init) => {
      const headers = new Headers(init.headers);
      %sreturn fetch(url, { ...init, headers });
    }),
    ...options,`
	version := func(drop string) string {
		return fixtureApp(t, "billing", "billing/common.mjs", "...options,", strings.Replace(client, "%s", drop, 1))
	}
	a := e.run(e.fork("base", "a").Name, version(""))
	kept := e.run(e.fork("base", "kept").Name, version(""))
	lost := e.run(e.fork("base", "lost").Name, version(`headers.delete("Idempotency-Key"); `))
	if d := e.diff(a.Fork, kept.Fork); !d.Equal {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}
	d := e.diff(a.Fork, lost.Fork)
	if d.Equal || len(d.Calls) == 0 {
		t.Fatalf("a lost key must show in the diff: %+v", d)
	}
	for _, c := range d.Calls {
		fields, _ := c["fields"].([]any)
		if len(fields) != 1 || fields[0].(map[string]any)["path"] != "idempotency_key" {
			t.Fatalf("only the key was lost: %v", c)
		}
	}
	report, _ := e.doppel("diff", a.Fork, lost.Fork)
	if !strings.Contains(string(report), "idempotency_key") {
		t.Fatalf("the report doesn't name it:\n%s", report)
	}

	// A recording from before keys were recorded says nothing about them, so it differs from neither.
	path := filepath.Join(a.Dir, "calls.jsonl")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old := strings.NewReplacer(`,"idempotency_key":"sent"`, "", `,"idempotency_key":"not sent"`, "").Replace(string(b))
	if old == string(b) || strings.Contains(old, "idempotency_key\"") {
		t.Fatalf("couldn't make an old recording from:\n%s", b)
	}
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, other := range []runOut{kept, lost} {
		if d := e.diff(a.Fork, other.Fork); !d.Equal {
			t.Fatalf("an old recording against %s: %+v", other.Fork, d)
		}
	}
}
