package e2e

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func verifyTrace(t *testing.T, r runOut) []string {
	t.Helper()
	var out []string
	for _, c := range serviceCalls(t, filepath.Join(r.Dir, "calls.jsonl"), "sms") {
		if strings.HasPrefix(c.Path, "/v2/") {
			out = append(out, c.Method+" "+strings.TrimPrefix(c.Path, "/v2/Services/VA00000000000000000000000000000001")+" "+strconv.Itoa(c.Status))
		}
	}
	return out
}

func TestTwilioVerify(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.verify.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "verify", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")
	ve := func(n string) string { return "VE0000000000000000000000000000000" + n }
	want := strings.Join([]string{
		"POST /Verifications 201", "POST /VerificationCheck 200", "POST /VerificationCheck 200", "POST /VerificationCheck 404",
		"POST /Verifications 201", "POST /Verifications 201", "POST /Verifications/" + ve("2") + " 200", "POST /VerificationCheck 404",
		"GET /Verifications/" + ve("2") + " 200",
		"POST /Verifications 201", "POST /VerificationCheck 200",
	}, "\n")
	for _, r := range []runOut{a, other} {
		if got := strings.Join(verifyTrace(t, r), "\n"); got != want {
			t.Fatalf("fork %s: Verify calls\n%s\nwant\n%s", r.Fork, got, want)
		}
		for _, w := range []string{
			`POST /login/start 200 {"sid":"` + ve("1") + `","status":"pending","attempts":1}`,
			`POST /login/check 401 {"error":"wrong code"}`,
			`POST /login/check 200 {"status":"approved"}`,
			`POST /login/check 410 {"error":"no pending verification"}`,
			`POST /login/start 200 {"sid":"` + ve("2") + `","status":"pending","attempts":2}`,
			`GET /login/` + ve("2") + ` 200 {"status":"canceled","channel":"sms","to":"+12025550143"}`,
			`POST /login/start 200 {"sid":"` + ve("3") + `","status":"pending","attempts":1}`,
		} {
			if !strings.Contains(r.Output, w) {
				t.Fatalf("fork %s output lacks %s:\n%s", r.Fork, w, r.Output)
			}
		}
	}
	if d := e.diff(a.Fork, other.Fork); !d.Equal {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}

	number := fixtureApp(t, "verify", "verify/server.mjs", "create({ to: contact,", `create({ to: contact.replace("+1202", "+1303"),`)
	c := e.run(e.fork("base", "c").Name, number)
	d := e.diff(a.Fork, c.Fork)
	missing, added := 0, 0
	for _, s := range d.SMS {
		switch s["change"] {
		case "only_in_a":
			missing++
		case "only_in_b":
			msg := s["b"].(map[string]any)
			if !strings.HasPrefix(msg["To"].(string), "+1303") || msg["Channel"] != "sms" || msg["Body"] != "Your Booking verification code is: 123456" {
				t.Fatalf("sms: %+v", d.SMS)
			}
			added++
		}
	}
	if d.Equal || missing != 3 || added != 3 {
		t.Fatalf("texts to another number must show in the sms section: %+v", d.SMS)
	}

	call := fixtureApp(t, "verify", "verify/server.mjs", `channel: channel ?? "sms"`, `channel: channel ?? "call"`)
	r := e.run(e.fork("base", "d").Name, call)
	d = e.diff(a.Fork, r.Fork)
	if d.Equal || len(d.SMS) != 3 || len(d.Calls) == 0 {
		t.Fatalf("a call instead of a text must show: %+v", d)
	}
	for _, s := range d.SMS {
		if s["change"] != "only_in_a" {
			t.Fatalf("sms: %+v", d.SMS)
		}
	}
	report, _ := e.doppel("diff", a.Fork, r.Fork)
	for _, w := range []string{"Your Booking verification code is: 123456", `"Channel": "call"`} {
		if !strings.Contains(string(report), w) {
			t.Fatalf("the report lacks %s:\n%s", w, report)
		}
	}
}
