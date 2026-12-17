package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func expectFile(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "expected.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExpectedChanges(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		refundBug := appCopy(t, "src/server.ts", `await stripe.refunds.create({ payment_intent: String(booking.payment_intent_id) });`, "")
		data, code := e.doppel("check", "--code", refundBug, "--keep")
		var original checkOut
		if err := json.Unmarshal(data, &original); err != nil || code != 1 || !original.Changed || len(original.Diff.Calls) != 2 || len(original.Diff.Emails) != 1 {
			t.Fatalf("refund bug: exit %d %s", code, data)
		}
		savedCheck := expectFile(t, data)
		approved := e.check(0, "--code", refundBug, "--expect", savedCheck)
		if !approved.Changed || approved.Diff.Equal || !approved.Expectations.AsExpected || len(approved.Expectations.Expected) != 3 {
			t.Fatalf("approval: %+v", approved)
		}
		diffData, code := e.doppel("diff", original.Forks[0], original.Forks[1])
		if code != 1 {
			t.Fatalf("saved diff: %d %s", code, diffData)
		}
		savedDiff := expectFile(t, diffData)
		var approvedDiff diffOut
		e.ok(&approvedDiff, "diff", original.Forks[0], original.Forks[1], "--expect="+savedDiff)
		if approvedDiff.Equal || !approvedDiff.Expectations.AsExpected {
			t.Fatalf("diff approval: %+v", approvedDiff)
		}

		manual := expectFile(t, []byte(`{"expect":[
{"id":"refund","section":"calls","match":{"change":"only_in_a","a":{"service":"stripe","kind":"request","method":"POST","path":"/v1/refunds","request":{"payment_intent":"pi_doppel00000000000001"}},"b":null}},
{"id":"webhook","section":"calls","match":{"change":"only_in_a","a":{"service":"stripe","kind":"webhook","method":"POST","path":"/webhooks/stripe","request":{"type":"charge.refunded","data":{"object":{"payment_intent":"pi_doppel00000000000001"}}}},"b":null}},
{"id":"email","section":"emails","match":{"change":"only_in_a","a":{"to":["sam.rivera@example.com"],"subject":"Refund issued"},"b":null}}
]}`))
		e.ok(nil, "diff", original.Forks[0], original.Forks[1], "--expect", manual)
		extra := appCopy(t, "src/server.ts", `await stripe.refunds.create({ payment_intent: String(booking.payment_intent_id) });`, "")
		replaceIn(t, filepath.Join(extra, "src", "server.ts"), `"Welcome to Booking"`, `"Welcome v2"`)
		changed := e.check(1, "--code", extra, "--expect", savedDiff)
		r := changed.Expectations
		if r.AsExpected || len(r.Expected) != 3 || len(r.Unmet) != 0 || len(r.Unexpected) != 1 || r.Unexpected[0].Section != "emails" {
			t.Fatalf("only the extra email should be unexpected: %+v", r)
		}

		slotBug := appCopy(t, "src/server.ts", `await stripe.refunds.create({ payment_intent: String(booking.payment_intent_id) });`, "")
		replaceIn(t, filepath.Join(slotBug, "src", "server.ts"), `await tx.run("UPDATE slots SET status = 'open' WHERE id = ?", [booking.slot_id]);`, "")
		slot := e.check(1, "--code", slotBug, "--expect", savedDiff).Expectations
		if slot.AsExpected || len(slot.Expected) != 3 || len(slot.Unmet) != 0 || len(slot.Unexpected) != 1 ||
			slot.Unexpected[0].Section != "database" || slot.Unexpected[0].Difference["table"] != "slots" || slot.Unexpected[0].Difference["column"] != "status" {
			t.Fatalf("only the slot's status should be unexpected: %+v", slot)
		}
		unmet := e.check(1, "--code", e.app, "--expect", savedDiff)
		if unmet.Changed || len(unmet.Expectations.Unexpected) != 0 || len(unmet.Expectations.Unmet) != 3 {
			t.Fatalf("missing intended refund change: %+v", unmet)
		}

		for _, args := range [][]string{
			{"diff", original.Forks[0], original.Forks[1], "--expect", manual},
			{"check", "--code", refundBug, "--expect", manual},
		} {
			args = append(args, "--format", "markdown", "--config", filepath.Join(e.app, e.b.config), "--store", e.store)
			out, err := exec.Command(bin, args...).CombinedOutput()
			if err != nil || !strings.HasPrefix(string(out), "**Behavior as expected.**") || !strings.Contains(string(out), "## Unexpected changes") || !strings.Contains(string(out), "## Unmet expectations") || !strings.Contains(string(out), "POST /v1/refunds -&gt; 200 (expected by refund)") {
				t.Fatalf("Markdown: %v %s", err, out)
			}
		}
	})
}

func TestExpectErrorsBeforeWork(t *testing.T) {
	t.Parallel()
	e := newEnv(t, backends[0])
	for _, cmd := range [][]string{{"check", "--code", e.app}, {"diff", "a", "b"}} {
		e.expectError("expect_not_found", append(cmd, "--expect", filepath.Join(t.TempDir(), "missing"))...)
		for _, data := range []string{`{`, `{"expect":[{"section":"emails","typo":true}]}`} {
			e.expectError("expect_invalid", append(cmd, "--expect", expectFile(t, []byte(data)))...)
		}
	}
	if _, err := os.Stat(e.store); !os.IsNotExist(err) {
		t.Fatalf("invalid expectations started work: %v", err)
	}
}

func TestExpectedScenarioExit(t *testing.T) {
	t.Parallel()
	e := sharedSnapshot(t, backends[0])
	code := appCopy(t, "scenario.ts", `const base =`, "process.exitCode = 3;\nconst base =")
	data, exit := e.doppel("check", "--code", code)
	if exit != 1 {
		t.Fatalf("scenario exit: %d %s", exit, data)
	}
	path := expectFile(t, data)
	c := e.check(0, "--code", code, "--expect", path)
	if !c.Changed || !c.Diff.Equal || !c.Expectations.AsExpected || len(c.Expectations.Expected) != 1 || c.Expectations.Expected[0].Section != "scenario" {
		t.Fatalf("scenario approval: %+v", c)
	}
}

func TestContainerExpectedChanges(t *testing.T) {
	t.Parallel()
	image := requireContainer(t)
	for _, b := range backends {
		t.Run(b.name, func(t *testing.T) {
			e := newEnv(t, b)
			e.app = wholeApp(t)
			cfgPath := filepath.Join(e.app, b.config)
			original, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			for _, place := range []string{"outside", "inside"} {
				path := expectFile(t, []byte(`{"expect":[]}`))
				if place == "inside" {
					path = filepath.Join(e.app, "expected.json")
					if err := os.WriteFile(path, []byte(`{"expect":[]}`), 0600); err != nil {
						t.Fatal(err)
					}
				}
				path, err := filepath.EvalSymlinks(path)
				if err != nil {
					t.Fatal(err)
				}
				var cfg map[string]any
				if err := json.Unmarshal(original, &cfg); err != nil {
					t.Fatal(err)
				}
				cfg["runtime"] = map[string]any{"image": image}
				cfg["run"] = map[string]any{"setup": [][]string{{"node", "-e", `const fs=require('fs');try { fs.writeFileSync(process.argv[1], 'changed'); } catch (e) { if (e.code==='EROFS'||e.code==='EACCES') process.exit(0); throw e; } throw Error('expect file was writable');`, path}}}
				data, _ := json.Marshal(cfg)
				if err := os.WriteFile(cfgPath, data, 0600); err != nil {
					t.Fatal(err)
				}

				cwd, err := os.Getwd()
				if err != nil {
					t.Fatal(err)
				}
				rel, err := filepath.Rel(cwd, path)
				if err != nil {
					t.Fatal(err)
				}
				c := e.check(0, "--code", e.app, "--expect="+rel)
				if !c.Expectations.AsExpected {
					t.Fatalf("%s: container approval: %+v", place, c)
				}
				if data, err := os.ReadFile(path); err != nil || string(data) != `{"expect":[]}` {
					t.Fatalf("%s: the expect file changed: %q %v", place, data, err)
				}
			}
		})
	}
}
