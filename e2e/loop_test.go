package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/state/postgres"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/space"
)

func TestSnapshotIsDeterministic(t *testing.T) {
	t.Parallel()
	forBackends(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)
		one := e.snapshot("one")
		two := e.snapshot("two")
		if one.Rows["users"] < 2000 || one.Rows["bookings"] < 5000 {
			t.Fatalf("seed too small: %v", one.Rows)
		}
		changes := diff.Compute(e.dump(filepath.Join(one.Path, "state")), e.dump(filepath.Join(two.Path, "state")))
		if n := changes.Count(); n != 0 {
			t.Fatalf("two snapshots from the same seed differ in %d rows", n)
		}
	})
}

func TestForkIsFastAndSmall(t *testing.T) {
	var warmWG sync.WaitGroup
	for _, b := range backends {
		if b.name == "postgres" {
			if _, err := postgres.BinDir(); err != nil {
				continue
			}
		}
		warmWG.Go(func() {
			_, _ = ensureSharedSnapshot(b)
		})
	}
	warmWG.Wait()
	forBackends(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		limit := time.Second
		if b.name == "postgres" {
			limit = 2 * time.Second
		}
		want := expectedMethod(t, e.store)
		sourcePath := filepath.Join(e.store, "snapshots", "base")
		start := time.Now()
		f := e.fork("base", forkName(t, "small"))
		elapsed := time.Since(start)
		if f.Method != want {
			t.Fatalf("method %s, want %s on this filesystem", f.Method, want)
		}
		if elapsed > limit || f.DurationMS > float64(limit.Milliseconds()) {
			t.Fatalf("fork took %s (clone %.1f ms), want under %s", elapsed, f.DurationMS, limit)
		}
		if want == "copy" {
			return
		}
		source := space.Tree(t, sourcePath)
		if used := space.Additional(source, space.Tree(t, f.Path)); used >= 1<<20 {
			t.Fatalf("fork added %d data bytes, want under 1 MB", used)
		}

		e.run(f.Name, "")
		size := treeSize(t, sourcePath)
		limitGrowth := max(size/10, 2<<20)
		if used := space.Additional(source, space.Tree(t, f.Path)); used >= limitGrowth {
			t.Fatalf("fork and run added %d data bytes; snapshot %d, want under %d", used, size, limitGrowth)
		}
	})
}

func treeSize(t *testing.T, dir string) int64 {
	var total int64
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if info, err := d.Info(); err == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return total
}

func TestForkFallsBackToCopy(t *testing.T) {
	t.Parallel()
	forBackends(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		e.extras = []string{"DOPPEL_CLONE=copy"}
		f := e.fork("base", forkName(t, "copy"))
		if f.Method != "copy" {
			t.Fatalf("method %s, want copy", f.Method)
		}
		e.extras = nil
		e.run(f.Name, "")
	})
}

func TestRunLeavesNothingRunning(t *testing.T) {
	t.Parallel()
	forBackends(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		f := e.fork("base", forkName(t, "a"))
		r := e.run(f.Name, "")
		if r.ExitCode != 0 || !strings.Contains(r.Output, `"final_status":"cancelled"`) {
			t.Fatalf("unexpected result: %+v", r)
		}
		if r.AppPID == 0 || groupAlive(r.AppPID) {
			t.Fatalf("app process group %d still running", r.AppPID)
		}
		if _, err := os.Stat(filepath.Join(f.Path, "state", "postmaster.pid")); err == nil {
			t.Fatal("postgres still running after the run")
		}

		broken := appCopy(t, "scenario.ts", `{ email: "sam.rivera@example.com"`, `{ email: "not-an-email"`)
		out, code := e.doppel("run", f.Name, "--code", broken)
		var res runOut
		json.Unmarshal(out, &res)
		if code != 1 || res.OK || res.ExitCode == 0 || !strings.Contains(res.Output, "400") {
			t.Fatalf("a failing scenario should exit 1 and report it: exit %d %s", code, out)
		}
		if groupAlive(res.AppPID) {
			t.Fatal("app left running after a failed scenario")
		}
	})
}

func TestConcurrentForksAreIsolated(t *testing.T) {
	t.Parallel()
	forBackends(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		snapBefore := e.dump(filepath.Join(e.store, "snapshots", "base", "state"))
		const n = 10
		names := make([]string, n)
		for i := range names {
			names[i] = e.fork("base", forkName(t, fmt.Sprint(i))).Name
		}
		results := make([]runOut, n)
		var wg sync.WaitGroup
		errs := make(chan string, n)
		for i := range names {
			wg.Add(1)
			go func() {
				defer wg.Done()
				out, code := e.doppel("run", names[i])
				if err := json.Unmarshal(out, &results[i]); err != nil || code != 0 || !results[i].OK {
					errs <- fmt.Sprintf("fork %s: exit %d %s", names[i], code, out)
				}
			}()
		}
		wg.Wait()
		close(errs)
		for msg := range errs {
			t.Error(msg)
		}
		if t.Failed() {
			return
		}
		for i := range names {
			if results[i].Calls["stripe"] != 5 || results[i].Calls["mail"] != 3 || results[i].Calls["sms"] != 6 {
				t.Fatalf("fork %s saw calls %v, want its own 5 stripe, 3 mail and 6 sms", names[i], results[i].Calls)
			}
		}
		for _, name := range names {
			tr, err := files.Scan(filepath.Join(e.store, "forks", name, "files"))
			if err != nil || len(tr.Files) != 2 {
				t.Fatalf("fork %s must have its own terms and receipt: %v %v", name, tr, err)
			}
		}
		original, err := files.Scan(filepath.Join(e.store, "snapshots", "base", "files"))
		if err != nil || len(original.Files) != 1 {
			t.Fatalf("running forks changed snapshot files: %v %v", original, err)
		}

		diffs := make(chan string, n)
		for i := 1; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				out, code := e.doppel("diff", names[0], names[i])
				var d diffOut
				if json.Unmarshal(out, &d) != nil || code != 0 || !d.Equal {
					diffs <- fmt.Sprintf("diff %s %s: exit %d %s", names[0], names[i], code, out)
				}
			}()
		}
		wg.Wait()
		close(diffs)
		for msg := range diffs {
			t.Error(msg)
		}
		if diff.Compute(snapBefore, e.dump(filepath.Join(e.store, "snapshots", "base", "state"))).Count() != 0 {
			t.Fatal("running forks changed the snapshot")
		}
	})
}

func TestPlantedSlotBug(t *testing.T) {
	t.Parallel()
	forBackends(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		good := e.fork("base", forkName(t, "good")).Name
		bad := e.fork("base", forkName(t, "bad")).Name
		e.run(good, "")
		e.run(bad, appCopy(t, "src/server.ts", `await tx.run("UPDATE slots SET status = 'open' WHERE id = ?", [booking.slot_id]);`, ""))
		d := e.diff(good, bad)
		if d.Equal || len(d.Database) != 1 || len(d.Files)+len(d.Calls)+len(d.Emails)+len(d.Responses)+len(d.Blocked) != 0 {
			t.Fatalf("want exactly one row difference: %+v", d)
		}
		row := d.Database[0]
		bSide, _ := row["b"].(map[string]any)
		cols, _ := bSide["columns"].(map[string]any)
		status, _ := cols["status"].(map[string]any)
		if row["table"] != "slots" || row["a"] != nil || bSide["kind"] != "update" || len(cols) != 1 || status["from"] != "open" || status["to"] != "booked" {
			t.Fatalf("want slots.status open -> booked only in the bad fork: %+v", row)
		}
	})
}

func TestPlantedRefundBug(t *testing.T) {
	t.Parallel()
	forBackends(t, func(t *testing.T, b backend) {
		app := appCopy(t, "", "", "")
		cmd := exec.Command("node", "make-refund-demo.mjs")
		cmd.Dir = app
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("prepare refund demo: %v\n%s", err, out)
		}
		e := sharedSnapshot(t, b)
		good := e.fork("base", forkName(t, "good")).Name
		bad := e.fork("base", forkName(t, "bad")).Name
		e.run(good, app)
		e.run(bad, filepath.Join(app, ".doppel-no-refund"))
		d := e.diff(good, bad)
		if len(d.Database) != 0 || len(d.Responses) != 0 || len(d.Files) != 0 {
			t.Fatalf("the refund bug should not change rows or responses: %+v", d)
		}
		if len(d.Calls) != 2 || len(d.Emails) != 1 {
			t.Fatalf("want 2 calls and 1 email only in the good fork: %+v", d)
		}
		refund, _ := d.Calls[0]["a"].(map[string]any)
		webhook, _ := d.Calls[1]["a"].(map[string]any)
		event, _ := webhook["request"].(map[string]any)
		email, _ := d.Emails[0]["a"].(map[string]any)
		if d.Calls[0]["change"] != "only_in_a" || refund["path"] != "/v1/refunds" ||
			d.Calls[1]["change"] != "only_in_a" || webhook["kind"] != "webhook" || event["type"] != "charge.refunded" ||
			d.Emails[0]["change"] != "only_in_a" || email["subject"] != "Refund issued" {
			t.Fatalf("unexpected differences: %+v", d)
		}
	})
}

func TestPlantedUnknownHost(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		good := e.fork("base", forkName(t, "good")).Name
		bad := e.fork("base", forkName(t, "bad")).Name
		r := e.run(good, "")
		if r.Blocked == nil || len(r.Blocked) != 0 || r.Calls["blocked"] != 0 {
			t.Fatalf("the demo app calls no other hosts, want blocked_hosts []: %+v", r)
		}
		update := `await db.run("UPDATE bookings SET payment_intent_id = ? WHERE id = ?", [intent.id, booking.id]);`
		r = e.run(bad, appCopy(t, "src/server.ts", update,
			`await fetch("https://api.analytics.example/v1/events", { method: "POST", body: JSON.stringify({ booking: booking.id }) }).catch(() => {});
  `+update))
		if strings.Join(r.Blocked, " ") != "api.analytics.example:443" || r.Calls["blocked"] != 1 {
			t.Fatalf("want the call to api.analytics.example:443 reported: blocked_hosts %v calls %v", r.Blocked, r.Calls)
		}
		d := e.diff(good, bad)
		if d.Equal || len(d.Blocked) != 1 || len(d.Database)+len(d.Files)+len(d.Calls)+len(d.Emails)+len(d.Responses) != 0 {
			t.Fatalf("want exactly one blocked call in the diff: %+v", d)
		}
		call, _ := d.Blocked[0]["b"].(map[string]any)
		if d.Blocked[0]["change"] != "only_in_b" || call["method"] != "CONNECT" || call["host"] != "api.analytics.example:443" {
			t.Fatalf("unexpected blocked call: %+v", d.Blocked[0])
		}
	})
}

func TestCheckNamesBlockedHostsWhenNothingChanged(t *testing.T) {
	t.Parallel()
	e := newEnv(t, backends[0])
	update := `await db.run("UPDATE bookings SET payment_intent_id = ? WHERE id = ?", [intent.id, booking.id]);`
	calling := func(body string) string {
		return appCopy(t, "src/server.ts", update, `await fetch("https://api.bank.example/v1/transfers", { method: "POST", body: "`+body+`" }).catch(() => {});
  for (let i = 0; i < 2; i++) await fetch("http://maps.example:8080/route", { method: "POST", body: "`+body+`" }).catch(() => {});
  `+update)
	}
	base, branch := calling("before"), calling("after")
	out, code := e.checkText("--base", base, "--code", branch)
	if code != 0 || !strings.Contains(out, "check: same behavior") ||
		!strings.Contains(out, "blocked calls to hosts doppel doesn't fake: api.bank.example:443 (1 call), maps.example:8080 (2 calls)\n") ||
		!strings.Contains(out, "doppel may miss a change in these calls, and what follows a real reply wasn't tested.") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	md, code := e.checkText("--base", base, "--code", branch, "--format", "markdown")
	if code != 0 || !strings.HasPrefix(md, "**Same behavior.**") || !strings.Contains(md, "`api.bank.example:443` (1 call), `maps.example:8080` (2 calls).") {
		t.Fatalf("exit %d:\n%s", code, md)
	}
	all, code := e.checkText("--base", base, "--code", branch, "--scenario", "all")
	if code != 0 || strings.Count(all, "To test it, record the host with fakes.http (see docs/fakes/http.md).\n") != 1 || !strings.Contains(all, "listed by scenario below:\n") ||
		!strings.Contains(all, "doppel doesn't fake: api.bank.example:443 (1 call), maps.example:8080 (2 calls)\n") {
		t.Fatalf("exit %d:\n%s", code, all)
	}
	t.Logf("text:\n%s\nmarkdown:\n%s\nall:\n%s", out, md, all)
}

func TestCallsAreRecorded(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		r := e.run(e.fork("base", forkName(t, "a")).Name, "")
		calls, err := record.Load(filepath.Join(r.Dir, "calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for i, c := range calls {
			if c.Seq != i+1 || c.Status == 0 || (c.Kind != record.Webhook && c.Response == nil) {
				t.Fatalf("call %d incomplete: %+v", i, c)
			}
			if c.Service == "app" {
				continue
			}
			if c.Service == "stripe" && c.Path == "/v1/payment_intents" {
				params, _ := c.Request.(map[string]any)
				methods, _ := params["automatic_payment_methods"].(map[string]any)
				if methods["allow_redirects"] != "never" && params["return_url"] == nil {
					t.Fatalf("Stripe refuses to confirm this payment intent without a return_url: %v", params)
				}
			}
			path := c.Path
			if c.Service == "s3" && strings.HasPrefix(path, "/invoices/") && strings.HasSuffix(path, ".json") {
				path = "/invoices/{booking}.json"
			}
			label := fmt.Sprintf("%s %s %s %s %d", c.Service, c.Kind, c.Method, path, c.Status)
			if c.Kind == record.Webhook {
				label += " " + diff.WebhookEvent(c.Request)
			}
			if c.Service == "mail" {
				label += " " + c.Request.(map[string]any)["subject"].(string)
			}
			got = append(got, label)
		}
		want := []string{
			"mail request POST /emails 200 Welcome to Booking",
			"stripe request POST /v1/payment_intents 200",
			"sms request POST /2010-04-01/Accounts/AC00000000000000000000000000000001/Messages.json 201",
			"sms webhook POST /webhooks/twilio 200 sent",
			"sms webhook POST /webhooks/twilio 200 delivered",
			"stripe request POST /v1/payment_intents/pi_doppel00000000000001/confirm 200",
			"s3 request PUT /invoices/{booking}.json 200",
			"mail request POST /emails 200 Booking confirmed",
			"stripe webhook POST /webhooks/stripe 200 payment_intent.succeeded",
			"stripe request POST /v1/refunds 200",
			"sms request POST /2010-04-01/Accounts/AC00000000000000000000000000000001/Messages.json 201",
			"mail request POST /emails 200 Refund issued",
			"stripe webhook POST /webhooks/stripe 200 charge.refunded",
			"sms webhook POST /webhooks/twilio 200 sent",
			"sms webhook POST /webhooks/twilio 200 delivered",
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("recorded calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
}

func TestWebhookSignatureIsVerified(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		code := appCopy(t, b.config, `"STRIPE_WEBHOOK_SECRET": "${DOPPEL_FAKE_STRIPE_WEBHOOK_SECRET}"`, `"STRIPE_WEBHOOK_SECRET": "whsec_wrong"`)
		f := e.fork("base", forkName(t, "a"))
		out, exit := e.doppel("run", f.Name, "--code", code)
		var r runOut
		json.Unmarshal(out, &r)
		if exit != 1 || r.OK || !strings.Contains(r.Output, "never became paid") {
			t.Fatalf("want the scenario to fail when signatures don't match: exit %d %s", exit, out)
		}
		calls, _ := record.Load(filepath.Join(r.Dir, "calls.jsonl"))
		stripe := 0
		for _, c := range calls {
			if c.Service == "stripe" && c.Kind == record.Webhook {
				stripe++
				if c.Status != 400 {
					t.Fatalf("webhook with a bad signature got %d, want 400", c.Status)
				}
			}
		}
		if stripe == 0 {
			t.Fatal("no Stripe webhook was delivered")
		}
	})
}

func TestAbsoluteRedirectsAreStable(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		code := appCopy(t, "src/server.ts", "async function handle(req: IncomingMessage, res: ServerResponse): Promise<void> {\n",
			"async function handle(req: IncomingMessage, res: ServerResponse): Promise<void> {\n"+
				"  if (req.url === \"/go\") {\n    res.writeHead(302, { location: `http://${req.headers.host}/health` });\n    res.end();\n    return;\n  }\n")

		replaceIn(t, filepath.Join(code, "src", "server.ts"), "() => console.log(`booking listening on http://127.0.0.1:${port}`)",
			"() => void withServices(() => sendMail(\"ops@example.com\", \"booted\", `admin at http://127.0.0.1:${port}/admin`))")
		scenario := filepath.Join(code, "scenario.ts")
		replaceIn(t, scenario, "const user = await call(", "await fetch(base + \"/go\");\nconst user = await call(")
		one := e.fork("base", forkName(t, "a")).Name
		two := e.fork("base", forkName(t, "b")).Name
		r := e.run(one, code)
		e.run(two, code)
		if d := e.diff(one, two); !d.Equal {
			t.Fatalf("same code with an absolute redirect: %+v", d)
		}
		calls, _ := record.Load(filepath.Join(r.Dir, "calls.jsonl"))
		var redirect, followed bool
		for _, c := range calls {
			if c.Path == "/go" && c.Status == 302 && c.Headers["location"] == "http://doppel-app/health" {
				redirect = true
			}
			if c.Path == "/health" && c.Service == "app" {
				followed = true
			}
		}
		if !redirect || !followed || r.Calls["app"] == 0 {
			t.Fatalf("want the redirect recorded as http://doppel-app/health and its follow-up recorded: %+v", calls[:2])
		}
	})
}

func TestPostgresWithoutLocale(t *testing.T) {
	t.Parallel()
	requirePostgres(t)
	e := newEnv(t, backend{"postgres", "doppel.postgres.json"})
	e.noLocale = true
	e.snapshot("base")
	f := e.fork("base", "nolocale")
	e.run(f.Name, "")
}
