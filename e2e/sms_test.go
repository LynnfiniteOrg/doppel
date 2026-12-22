package e2e

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

var smsDate = regexp.MustCompile(`^Mon, 05 Jan 2026 09:00:[0-5]\d \+0000$`)

const skipCancelSMS = "await sendSms(booking.user_id, id, `Booking ${id} is cancelled.`);"

func (e *env) smsMessages(fork string) map[string]string {
	e.t.Helper()
	statuses := map[string]string{}
	for _, table := range e.dump(filepath.Join(e.store, "forks", fork, "state")) {
		if table.Name != "sms_messages" {
			continue
		}
		for _, row := range table.Rows {
			statuses[row["sid"].(string)] = row["status"].(string)
		}
	}
	return statuses
}

func TestSMSFake(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		a := e.run(e.fork("base", forkName(t, "a")).Name, "")
		other := e.run(e.fork("base", forkName(t, "b")).Name, "")
		for _, r := range []runOut{a, other} {
			if r.Calls["sms"] != 6 {
				t.Fatalf("fork %s recorded %v, want 6 sms calls", r.Fork, r.Calls)
			}
			calls, err := record.Load(filepath.Join(r.Dir, "calls.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			var sids []string
			for _, c := range calls {
				if c.Service != "sms" || c.Kind != record.Request {
					continue
				}
				m := c.Response.(map[string]any)
				if !smsDate.MatchString(fmt.Sprint(m["date_created"])) || m["status"] != "queued" || c.Status != 201 {
					t.Fatalf("%s: %+v", r.Fork, c)
				}
				sids = append(sids, m["sid"].(string))
			}
			if strings.Join(sids, " ") != "SM00000000000000000000000000000001 SM00000000000000000000000000000002" {
				t.Fatalf("%s: sids %v", r.Fork, sids)
			}

			for _, c := range calls {
				if c.Service == "sms" && c.Kind == record.Webhook && c.Status != 200 {
					t.Fatalf("%s: callback got %d: %+v", r.Fork, c.Status, c)
				}
			}
			got := e.smsMessages(r.Fork)
			if len(got) != 2 || got["SM00000000000000000000000000000001"] != "delivered" || got["SM00000000000000000000000000000002"] != "delivered" {
				t.Fatalf("%s: sms_messages %v", r.Fork, got)
			}
		}
		if d := e.diff(a.Fork, other.Fork); !d.Equal || len(d.SMS) != 0 {
			t.Fatalf("the same code must give an empty diff: %+v", d)
		}
	})
}

func TestSMSPlantedBug(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		good := e.fork("base", forkName(t, "good")).Name
		bad := e.fork("base", forkName(t, "bad")).Name
		e.run(good, "")
		e.run(bad, appCopy(t, "src/server.ts", skipCancelSMS, ""))
		d := e.diff(good, bad)
		if d.Equal || len(d.SMS) != 1 || len(d.Calls) != 2 || len(d.Database) != 1 ||
			len(d.Files)+len(d.Emails)+len(d.Responses)+len(d.Blocked)+len(d.Setup) != 0 {
			t.Fatalf("want the missing text, its two callbacks and its row: %+v", d)
		}
		msg, _ := d.SMS[0]["a"].(map[string]any)
		if d.SMS[0]["change"] != "only_in_a" || msg["To"] != "+12025550142" || !strings.Contains(msg["Body"].(string), "is cancelled.") {
			t.Fatalf("sms: %+v", d.SMS)
		}
		for _, c := range d.Calls {
			a, _ := c["a"].(map[string]any)
			if c["change"] != "only_in_a" || a["service"] != "sms" || a["kind"] != "webhook" {
				t.Fatalf("calls: %+v", d.Calls)
			}
		}
		if d.Database[0]["table"] != "sms_messages" {
			t.Fatalf("database: %+v", d.Database)
		}

		for format, want := range map[string][]string{"text": {"\nsms\n", "is cancelled."}, "markdown": {"## SMS\n\n0 added, 1 missing, 0 changed.", "is cancelled."}} {
			out, err := exec.Command(bin, "diff", good, bad, "--format", format, "--config", filepath.Join(e.app, e.b.config), "--store", e.store).Output()
			if ex, ok := err.(*exec.ExitError); !ok || ex.ExitCode() != 1 {
				t.Fatalf("%s report: %v\n%s", format, err, out)
			}
			for _, w := range want {
				if !strings.Contains(string(out), w) {
					t.Fatalf("%s report lacks %q:\n%s", format, w, out)
				}
			}
		}
	})
}

func TestSMSCallbackSignatureIsVerified(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		code := appCopy(t, b.config, `"TWILIO_AUTH_TOKEN": "${DOPPEL_FAKE_SMS_AUTH_TOKEN}"`, `"TWILIO_AUTH_TOKEN": "wrong"`)
		r := e.run(e.fork("base", forkName(t, "a")).Name, code)
		calls, err := record.Load(filepath.Join(r.Dir, "calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		callbacks := 0
		for _, c := range calls {
			if c.Service == "sms" && c.Kind == record.Webhook {
				callbacks++
				if c.Status != 403 {
					t.Fatalf("a callback with a bad signature got %d, want 403", c.Status)
				}
			}
		}
		if callbacks != 4 {
			t.Fatalf("want 4 callbacks, got %d", callbacks)
		}
		for sid, status := range e.smsMessages(r.Fork) {
			if status != "queued" {
				t.Fatalf("%s is %s, want queued", sid, status)
			}
		}
	})
}
