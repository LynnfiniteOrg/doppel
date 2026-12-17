package e2e

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestLiveInboxAndWait(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.inbox.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "inbox", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	fa, fb := e.fork("base", "a").Name, e.fork("base", "b").Name
	ra := e.run(fa, "")
	e.run(fb, "")

	var out struct {
		OK               bool   `json:"ok"`
		EmailToken       string `json:"emailToken"`
		SecondEmailIndex int    `json:"secondEmailIndex"`
		OTPText          string `json:"otpText"`
		WebhookEvent     string `json:"webhookEvent"`
		SlackChannel     string `json:"slackChannel"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(ra.Output)), &out); err != nil || !out.OK {
		t.Fatalf("unexpected scenario output %q: %v", ra.Output, err)
	}
	if out.EmailToken == "" || out.SecondEmailIndex <= 0 || !strings.Contains(out.OTPText, "Your OTP is ") || out.WebhookEvent != "order.done" || out.SlackChannel != "#ops" {
		t.Fatalf("incomplete scenario assertions: %+v", out)
	}

	d := e.diff(fa, fb)
	if !d.Equal || len(d.Database)+len(d.Calls)+len(d.Emails)+len(d.SMS)+len(d.Responses)+len(d.Blocked) != 0 {
		t.Fatalf("same code across two forks must produce an empty diff: %+v", d)
	}

	calls, err := record.Load(filepath.Join(ra.Dir, "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range calls {
		if strings.HasPrefix(c.Path, "/_doppel/inbox") || strings.HasPrefix(c.Path, "/_doppel/wait") {
			t.Fatalf("control endpoint must not be recorded in calls.jsonl: %+v", c)
		}
	}
}

func TestWaitSQLPredicateAcrossBackends(t *testing.T) {
	t.Parallel()
	forBackends(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)
		scenario := `
import assert from "node:assert/strict";

const base = process.env.DOPPEL_APP_URL;
async function api(method, path, body) {
  const res = await fetch(base + path, {
    method,
    headers: body === undefined ? {} : { "content-type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const payload = await res.json();
  if (!res.ok) throw new Error(method + " " + path + ": " + res.status + " " + JSON.stringify(payload));
  return payload;
}

const user = await api("POST", "/users", { email: "wait.test@example.com", name: "Wait Test", phone: "+12025550199" });
const { slots } = await api("GET", "/slots?limit=5");
const booked = await api("POST", "/bookings", { user_id: user.id, slot_id: slots[0].id });
await api("POST", "/bookings/" + booked.booking.id + "/pay", { payment_method: "pm_card_visa" });

const w1 = await fetch(base + "/_doppel/wait?for=" + encodeURIComponent("SELECT COUNT(*) FROM bookings WHERE status = 'paid'") + "&timeout=10s");
assert.equal(w1.status, 200);
assert.equal((await w1.json()).matched, true);

const w2 = await fetch(base + "/_doppel/wait?for=sql&query=" + encodeURIComponent("SELECT 1 FROM bookings WHERE id = '" + booked.booking.id + "' LIMIT 1") + "&timeout=5s");
assert.equal(w2.status, 200);
assert.equal((await w2.json()).matched, true);

const bad = await fetch(base + "/_doppel/wait?for=" + encodeURIComponent("DELETE FROM bookings"));
assert.equal(bad.status, 400);

const miss = await fetch(base + "/_doppel/wait?for=" + encodeURIComponent("SELECT COUNT(*) FROM bookings WHERE 1 = 0") + "&timeout=250ms");
assert.equal(miss.status, 504);
assert.equal((await miss.json()).matched, false);

console.log(JSON.stringify({ ok: true, booking: booked.booking.id }));
`
		writeTestFile(t, filepath.Join(e.app, "wait-sql.mjs"), []byte(scenario))
		editConfig(t, e.app, b.config, func(c map[string]any) {
			c["scenarios"].(map[string]any)["wait-sql"] = map[string]any{"command": []string{"node", "wait-sql.mjs"}}
		})
		e.snapshot("base")
		fa, fb := e.fork("base", "a").Name, e.fork("base", "b").Name
		ra := e.runScenario(fa, "wait-sql")
		e.runScenario(fb, "wait-sql")
		if d := e.diff(fa, fb); !d.Equal {
			t.Fatalf("same code across two forks: %+v", d)
		}
		calls, err := record.Load(filepath.Join(ra.Dir, "calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range calls {
			if strings.HasPrefix(c.Path, "/_doppel/wait") {
				t.Fatalf("/_doppel/wait must not be recorded: %+v", c)
			}
		}
	})
}
