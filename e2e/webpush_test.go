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

func TestWebPushFake(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.webpush.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "webpush", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")

	const sub = "/push/sub_doppel0000000000000"
	for _, r := range []runOut{a, other} {
		if len(r.Blocked) != 0 {
			t.Fatalf("fork %s blocked %v", r.Fork, r.Blocked)
		}
		calls := serviceCalls(t, filepath.Join(r.Dir, "calls.jsonl"), "webpush")
		var trace []string
		for _, c := range calls {
			trace = append(trace, c.Method+" "+c.Path+" "+strconv.Itoa(c.Status))
		}
		want := strings.Join([]string{
			"POST /_doppel/subscriptions 201",
			"POST /_doppel/subscriptions/expire 200",
			"POST " + sub + "1 410",
			"POST " + sub + "2 201",
			"POST " + sub + "3 201",
			"POST /_doppel/throttle 200",
			"POST " + sub + "2 429",
			"POST " + sub + "2 201",
			"POST " + sub + "3 201",
		}, "\n")
		if got := strings.Join(trace, "\n"); got != want {
			t.Fatalf("fork %s Web Push calls\n%s\nwant\n%s", r.Fork, got, want)
		}
		got := mustJSON(t, calls[3].Request)
		wantPush := `{"encoding":"aes128gcm","payload":{"body":"Ada at 09:00","title":"Booking confirmed","url":"/bookings/41"},` +
			`"to":"http://doppel-fake-webpush` + sub + `2","topic":"booking-41","ttl":3600,"urgency":"high",` +
			`"vapid":{"key":"BMEB-7pLQMQALlqClYROC5w9HrK-k1Vq_24eInXFytjSdw-Jkb2uwvbdNioVMbl6ZOccUnauHW41-S4eSgpBn1A","subject":"mailto:alerts@example.com"}}`
		if got != wantPush {
			t.Fatalf("fork %s push\n%s\nwant\n%s", r.Fork, got, wantPush)
		}
	}

	var stored, deliveries []string
	for _, table := range e.dump(filepath.Join(e.store, "forks", a.Fork, "state")) {
		for _, row := range table.Rows {
			switch table.Name {
			case "subscriptions":
				stored = append(stored, fmt.Sprint(row["device"], " ", row["endpoint"]))
			case "deliveries":
				deliveries = append(deliveries, fmt.Sprint(row["booking"], " ", row["device"], " ", row["status"], " ", row["attempts"]))
			}
		}
	}
	if got := strings.Join(stored, ", "); got != "laptop http://doppel-fake-webpush"+sub+"2, tablet http://doppel-fake-webpush"+sub+"3" {
		t.Fatalf("stored subscriptions: %s", got)
	}
	if got := strings.Join(deliveries, ", "); got != "41 phone 410 1, 41 laptop 201 1, 41 tablet 201 1, 42 laptop 201 2, 42 tablet 201 1" {
		t.Fatalf("deliveries: %s", got)
	}
	if d := e.diff(a.Fork, other.Fork); !d.Equal || len(d.Database) != 0 {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}

	changed := fixtureApp(t, "webpush", "alerts/server.mjs", "url: `/bookings/${booking.id}` }", "url: `/bookings/${booking.id}`, badge: \"/badge.png\" }")
	c := e.run(e.fork("base", "c").Name, changed)
	d := e.diff(a.Fork, c.Fork)
	if d.Equal || len(d.Database)+len(d.Responses)+len(d.Blocked) != 0 || len(d.Calls) != 2 {
		t.Fatalf("only push and the refused pushes may differ: %+v", d)
	}
	for _, call := range d.Calls {
		if call["change"] != "changed" || !strings.Contains(mustJSON(t, call["fields"]), `"path":"request.payload.badge"`) {
			t.Fatalf("refused pushes: %v", d.Calls)
		}
	}
	equal, push := e.section(a.Fork, c.Fork, "push")
	if equal || len(push) != 4 {
		t.Fatalf("want the four notifications changed: %v", push)
	}
	for _, p := range push {
		if p["change"] != "changed" || !strings.Contains(mustJSON(t, p["fields"]), `"payload.badge"`) {
			t.Fatalf("push: %v", push)
		}
	}
	report, _ := exec.Command(bin, "diff", a.Fork, c.Fork, "--format", "markdown", "--config", filepath.Join(e.app, e.b.config), "--store", e.store).Output()
	if !bytes.Contains(report, []byte("## Push notifications")) || !bytes.Contains(report, []byte("Booking confirmed")) {
		t.Fatalf("Markdown report:\n%s", report)
	}

	dropped := fixtureApp(t, "webpush", "alerts/server.mjs", `ORDER BY id").all()) out.push`, `ORDER BY id").all().filter((s) => s.device !== "tablet")) out.push`)
	m := e.run(e.fork("base", "m").Name, dropped)
	for _, dir := range [][2]string{{a.Fork, m.Fork}, {m.Fork, a.Fork}} {
		_, push = e.section(dir[0], dir[1], "push")
		want := map[bool]string{true: "only_in_a", false: "only_in_b"}[dir[0] == a.Fork]
		if len(push) != 2 {
			t.Fatalf("want the tablet's two notifications %s: %v", want, push)
		}
		for _, p := range push {
			side := map[string]string{"only_in_a": "a", "only_in_b": "b"}[want]
			if p["change"] != want || !strings.Contains(mustJSON(t, p[side]), sub+"3") {
				t.Fatalf("want the tablet's two notifications %s: %v", want, push)
			}
		}
	}
}
