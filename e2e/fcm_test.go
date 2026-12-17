package e2e

import (
	"bytes"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestFCMFake(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.fcm.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "fcm", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")

	const send = "POST /v1/projects/booking-demo/messages:send "
	for _, r := range []runOut{a, other} {
		if len(r.Blocked) != 0 {
			t.Fatalf("fork %s blocked %v", r.Fork, r.Blocked)
		}
		calls := serviceCalls(t, filepath.Join(r.Dir, "calls.jsonl"), "fcm")
		var trace []string
		for _, c := range calls {
			trace = append(trace, c.Method+" "+c.Path+" "+strconv.Itoa(c.Status))
		}
		want := strings.Join([]string{
			"POST /token 200",
			"POST /iid/v1:batchAdd 200",
			"POST /_doppel/tokens/unregister 200",
			send + "200", send + "404", send + "429", send + "200", send + "200", send + "200",
		}, "\n")
		if got := strings.Join(trace, "\n"); got != want {
			t.Fatalf("fork %s FCM calls\n%s\nwant\n%s", r.Fork, got, want)
		}
		got := mustJSON(t, calls[3].Request)
		wantSend := `{"message":{"android":{"priority":"high","ttl":"3600s"},"data":{"booking":"42"},"notification":{"body":"Babbage at 14:30","title":"Booking confirmed"},"token":"phone-token-1"}}`
		if got != wantSend || mustJSON(t, calls[3].Response) != `{"name":"projects/booking-demo/messages/0:1767603600000000%doppel0000000001"}` {
			t.Fatalf("fork %s send\n%s\n%v", r.Fork, got, calls[3].Response)
		}
		if s := mustJSON(t, calls[0]); strings.Contains(s, "ya29.") || strings.Contains(s, "eyJ") {
			t.Fatalf("fork %s recorded a credential: %s", r.Fork, s)
		}
	}

	var devices, deliveries []string
	for _, table := range e.dump(filepath.Join(e.store, "forks", a.Fork, "state")) {
		for _, row := range table.Rows {
			switch table.Name {
			case "devices":
				devices = append(devices, fmt.Sprint(row["device"]))
			case "deliveries":
				deliveries = append(deliveries, fmt.Sprint(row["target"], " ", row["status"], " ", row["attempts"], " ", row["error"]))
			}
		}
	}
	if got := strings.Join(devices, " "); got != "phone watch laptop" {
		t.Fatalf("devices: %s", got)
	}
	wantDeliveries := "phone-token-1 200 1 <nil>, tablet-token-1 404 1 UNREGISTERED, doppel-quota-exceeded-watch 200 2 <nil>, laptop-token-1 200 1 <nil>, /topics/bookings 200 1 <nil>"
	if got := strings.Join(deliveries, ", "); got != wantDeliveries {
		t.Fatalf("deliveries: %s", got)
	}
	if d := e.diff(a.Fork, other.Fork); !d.Equal || len(d.Database) != 0 {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}

	changed := fixtureApp(t, "fcm", "devices/server.mjs", "body: `${booking.room} at ${booking.at}`", "body: `${booking.room}, ${booking.at}`")
	c := e.run(e.fork("base", "c").Name, changed)
	d := e.diff(a.Fork, c.Fork)
	if d.Equal || len(d.Database)+len(d.Responses)+len(d.Blocked) != 0 || len(d.Calls) != 2 {
		t.Fatalf("only push and the refused sends may differ: %+v", d)
	}
	for _, call := range d.Calls {
		if call["change"] != "changed" || !strings.Contains(mustJSON(t, call["fields"]), `"path":"request.message.notification.body"`) {
			t.Fatalf("refused sends: %v", d.Calls)
		}
	}
	equal, push := e.section(a.Fork, c.Fork, "push")
	if equal || len(push) != 4 {
		t.Fatalf("want the four notifications changed: %v", push)
	}
	for _, p := range push {
		if p["change"] != "changed" || !strings.Contains(mustJSON(t, p["fields"]), `"notification.body"`) {
			t.Fatalf("push: %v", push)
		}
	}
	report, _ := exec.Command(bin, "diff", a.Fork, c.Fork, "--format", "markdown", "--config", filepath.Join(e.app, e.b.config), "--store", e.store).Output()
	if !bytes.Contains(report, []byte("## Push notifications")) || !bytes.Contains(report, []byte("/topics/bookings")) {
		t.Fatalf("Markdown report:\n%s", report)
	}

	dropped := fixtureApp(t, "fcm", "devices/server.mjs", `ORDER BY id").all()) out.push`, `ORDER BY id").all().filter((d) => d.device !== "laptop")) out.push`)
	m := e.run(e.fork("base", "m").Name, dropped)
	for _, dir := range [][2]string{{a.Fork, m.Fork}, {m.Fork, a.Fork}} {
		_, push = e.section(dir[0], dir[1], "push")
		want, side := "only_in_a", "a"
		if dir[0] != a.Fork {
			want, side = "only_in_b", "b"
		}
		if len(push) != 1 || push[0]["change"] != want || !strings.Contains(mustJSON(t, push[0][side]), `"to":"laptop-token-1"`) {
			t.Fatalf("want the laptop's notification %s: %v", want, push)
		}
	}
}
