package e2e

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var shopSignature = regexp.MustCompile(`^t=17676036[0-5]\d,v1=[0-9a-f]+$`)

func (e *env) section(a, b, name string) (bool, []map[string]any) {
	e.t.Helper()
	out, code := e.doppel("diff", a, b)
	if code > 1 {
		e.t.Fatalf("diff %s %s: exit %d: %s", a, b, code, out)
	}
	var report map[string]json.RawMessage
	if err := json.Unmarshal(out, &report); err != nil {
		e.t.Fatalf("diff %s %s: %v: %s", a, b, err, out)
	}
	var items []map[string]any
	if raw, ok := report[name]; ok {
		if err := json.Unmarshal(raw, &items); err != nil {
			e.t.Fatal(err)
		}
	}
	return code == 0, items
}

func TestWebhooksSink(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.webhooks.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "webhooks", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")

	for _, r := range []runOut{a, other} {
		if r.Calls["webhooks"] != 7 || len(r.Blocked) != 0 {
			t.Fatalf("fork %s recorded %v, blocked %v", r.Fork, r.Calls, r.Blocked)
		}
		var trace []string
		for _, c := range serviceCalls(t, filepath.Join(r.Dir, "calls.jsonl"), "webhooks") {
			req := c.Request.(map[string]any)
			trace = append(trace, c.Method+" "+req["url"].(string)+" "+strconv.Itoa(c.Status))
			h := req["headers"].(map[string]any)
			sig, _ := h["x-shop-signature"].(string)
			if !shopSignature.MatchString(sig) || h["x-shop-event"] != "order.created" || req["event"] != "order.created" || h["user-agent"] != nil {
				t.Fatalf("fork %s: headers %v", r.Fork, req)
			}
		}
		want := strings.Join([]string{
			"POST http://doppel-fake-webhooks/hooks/acme/orders?source=shop 200",
			"POST http://doppel-fake-webhooks/hooks/legacy/notify 200",
			"POST http://doppel-fake-webhooks/hooks/flaky/orders 503",
			"POST http://doppel-fake-webhooks/hooks/flaky/orders 200",
			"POST http://doppel-fake-webhooks/hooks/acme/orders?source=shop 200",
			"POST http://doppel-fake-webhooks/hooks/legacy/notify 200",
			"POST http://doppel-fake-webhooks/hooks/flaky/orders 200",
		}, "\n")
		if got := strings.Join(trace, "\n"); got != want {
			t.Fatalf("fork %s deliveries\n%s\nwant\n%s", r.Fork, got, want)
		}
	}
	var urls []string
	for _, table := range e.dump(filepath.Join(e.store, "forks", a.Fork, "state")) {
		if table.Name == "hooks" {
			for _, row := range table.Rows {
				urls = append(urls, row["url"].(string))
			}
		}
	}
	if strings.Join(urls, " ") != "http://doppel-fake-webhooks/hooks/acme/orders?source=shop http://doppel-fake-webhooks/hooks/legacy/notify http://doppel-fake-webhooks/hooks/flaky/orders" {
		t.Fatalf("stored targets: %v", urls)
	}
	if d := e.diff(a.Fork, other.Fork); !d.Equal || len(d.Database) != 0 {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}

	changed := fixtureApp(t, "webhooks", "shop/server.mjs", `quantity: order.quantity }`, `quantity: order.quantity, gift: true }`)
	c := e.run(e.fork("base", "c").Name, changed)
	d := e.diff(a.Fork, c.Fork)
	if d.Equal || len(d.Calls)+len(d.Database)+len(d.Responses)+len(d.Blocked) != 0 {
		t.Fatalf("only webhooks may differ: %+v", d)
	}
	equal, hooks := e.section(a.Fork, c.Fork, "webhooks")
	if equal || len(hooks) != 5 {
		t.Fatalf("want the five JSON deliveries changed: %v", hooks)
	}
	for _, h := range hooks {
		if h["change"] != "changed" || !strings.Contains(mustJSON(t, h["fields"]), `"body.order.gift"`) {
			t.Fatalf("webhooks: %v", hooks)
		}
	}
	report, _ := exec.Command(bin, "diff", a.Fork, c.Fork, "--format", "markdown", "--config", filepath.Join(e.app, e.b.config), "--store", e.store).Output()
	if !bytes.Contains(report, []byte("## Webhooks sent")) || !bytes.Contains(report, []byte("doppel-fake-webhooks/hooks/acme/orders")) {
		t.Fatalf("Markdown report:\n%s", report)
	}

	dropped := fixtureApp(t, "webhooks", "shop/server.mjs", "for (const hook of hooks) await", `for (const hook of hooks.filter((h) => h.encoding !== "form")) await`)
	m := e.run(e.fork("base", "m").Name, dropped)
	_, hooks = e.section(a.Fork, m.Fork, "webhooks")
	if len(hooks) != 2 {
		t.Fatalf("want the two form deliveries only in a: %v", hooks)
	}
	for _, h := range hooks {
		if h["change"] != "only_in_a" || !strings.Contains(mustJSON(t, h["a"]), "/hooks/legacy/notify") {
			t.Fatalf("want the two form deliveries only in a: %v", hooks)
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
