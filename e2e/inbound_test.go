package e2e

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/state"
)

func TestInboundMail(t *testing.T) {
	t.Parallel()
	for _, provider := range []string{"mailgun", "sendgrid", "postmark"} {
		t.Run(provider, func(t *testing.T) {
			b := backend{"sqlite", "doppel." + provider + ".json"}
			e := &env{t: t, b: b, app: fixtureApp(t, "inbound", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
			e.snapshot("base")
			a := e.run(e.fork("base", "a").Name, "")
			other := e.run(e.fork("base", "b").Name, "")
			var messageID string
			for _, r := range []runOut{a, other} {
				hooks := inboundDeliveries(t, r, provider)
				if len(hooks) != 2 || hooks[0].Status != 200 || hooks[1].Status != 401 {
					t.Fatalf("fork %s: deliveries %+v\n%s", r.Fork, hooks, r.Output)
				}
				var tickets, replies []state.Row
				for _, table := range e.dump(filepath.Join(e.store, "forks", r.Fork, "state")) {
					switch table.Name {
					case "tickets":
						tickets = table.Rows
					case "replies":
						replies = table.Rows
					}
				}
				if len(tickets) != 1 || len(replies) != 1 {
					t.Fatalf("fork %s: tickets %v replies %v", r.Fork, tickets, replies)
				}
				messageID = fmt.Sprint(tickets[0]["message_id"])
				rep := replies[0]
				if rep["in_reply_to"] != messageID || rep["body"] != "Tuesday at 10 works." || rep["host"] != "desk.doppel.test" || !strings.Contains(fmt.Sprint(rep["sender"]), "ada@example.com") {
					t.Fatalf("fork %s: reply %v (ticket %v)", r.Fork, rep, tickets[0])
				}
			}
			if messageID == "" {
				t.Fatal("the seed stored no Message-ID")
			}
			if d := e.diff(a.Fork, other.Fork); !d.Equal || len(d.Database) != 0 {
				t.Fatalf("the same code must give an empty diff: %+v", d)
			}

			changed := fixtureApp(t, "inbound", "desk/server.mjs", "const body = msg.text.trim();", "const body = msg.text.trim().toUpperCase();")
			cr := e.run(e.fork("base", "c").Name, changed)
			d := e.diff(a.Fork, cr.Fork)
			if d.Equal || len(d.Database) == 0 {
				t.Fatalf("a changed reply must show in the database: %+v", d)
			}
			var webhook map[string]any
			for _, c := range d.Calls {
				if c["change"] == "changed" && strings.Contains(fmt.Sprint(c["a"]), "/inbound/"+provider) {
					webhook = c
				}
			}
			if webhook == nil {
				t.Fatalf("the delivery's changed answer must show in calls: %+v", d.Calls)
			}
			if out, _ := json.Marshal(d); !strings.Contains(string(out), "TUESDAY AT 10 WORKS.") {
				t.Fatalf("the diff lacks the changed reply: %s", out)
			}
			if out, _ := json.Marshal(d.Calls); strings.Contains(string(out), "eve@example.com") {
				t.Fatalf("the refused forgery must not differ: %s", out)
			}
		})
	}
}

func inboundDeliveries(t *testing.T, r runOut, provider string) []record.Call {
	t.Helper()
	var out []record.Call
	for _, c := range serviceCalls(t, filepath.Join(r.Dir, "calls.jsonl"), provider) {
		if c.Kind == record.Webhook && c.Path == "/inbound/"+provider {
			out = append(out, c)
		}
	}
	return out
}
