package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/shim"
)

const smtpScenario = `(async () => {
 for (const who of ["ada", "bob"]) {
  const r = await fetch(process.env.DOPPEL_APP_URL + "/book?who=" + who, { method: "POST" });
  if (!r.ok) throw Error(who + ": " + r.status + " " + await r.text());
 }
})().catch(err => { console.error(err); process.exitCode = 1; });
`

func smtpProject(t *testing.T, dir string, command []string, ready map[string]any, files map[string]string) {
	t.Helper()
	files["scenario.cjs"] = smtpScenario
	ready["timeout"] = "30s"
	cfg := map[string]any{
		"state":     map[string]any{"type": "sqlite"},
		"env":       map[string]any{"SMTP_HOST": "${DOPPEL_FAKE_SMTP_HOST}", "SMTP_PORT": "${DOPPEL_FAKE_SMTP_PORT}"},
		"app":       map[string]any{"command": command, "ready": ready},
		"scenarios": map[string]any{"default": map[string]any{"command": []string{"node", "scenario.cjs"}}},
		"fakes":     map[string]any{"mail": map[string]any{"provider": "smtp"}},
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, contents := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "doppel.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func checkSMTPLoop(t *testing.T, app, changed, wantField string) {
	t.Helper()
	e := &env{t: t, app: app, b: backend{"sqlite", "doppel.json"}, store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	for _, f := range []string{"a", "b", "c"} {
		e.fork("base", f)
	}
	a := e.run("a", "")
	e.run("b", "")
	e.run("c", changed)
	if a.Calls["mail"] != 2 {
		t.Fatalf("recorded %v, want 2 mail calls", a.Calls)
	}
	calls, err := record.Load(filepath.Join(a.Dir, "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range calls {
		if c.Service != "mail" {
			continue
		}
		email := c.Request.(map[string]any)
		if c.Method != "SMTP" || c.Status != 250 || email["text"] == nil || email["subject"] == nil {
			t.Fatalf("mail call: %+v", c)
		}
		if s, _ := json.Marshal(email); strings.Contains(string(s), "127.0.0.1") || !strings.Contains(string(s), "doppel-fake-smtp") {
			t.Fatalf("the fake's address isn't normalized: %s", s)
		}
	}
	if d := e.diff("a", "b"); !d.Equal {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}
	d := e.diff("a", "c")
	if d.Equal || len(d.Emails) != 2 || len(d.Calls) != 0 || len(d.Responses) != 0 || len(d.Database) != 0 {
		t.Fatalf("the changed email must show as two emails entries and nothing else: %+v", d)
	}
	for _, em := range d.Emails {
		fields, _ := json.Marshal(em["fields"])
		if em["change"] != "changed" || !strings.Contains(string(fields), `"`+wantField+`"`) {
			t.Fatalf("emails entry: %+v", em)
		}
	}
}

const goSMTPApp = `package main

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/smtp"
	"os"
	"strings"
	"time"
)

const subject = "Booking confirmed"

func main() {
	f, err := os.OpenFile(os.Getenv("DOPPEL_SQLITE_PATH"), os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		panic(err)
	}
	f.Close()
	l, err := net.Listen("unix", os.Getenv("DOPPEL_APP_SOCKET"))
	if err != nil {
		panic(err)
	}
	println("APP_READY")
	addr := net.JoinHostPort(os.Getenv("SMTP_HOST"), os.Getenv("SMTP_PORT"))
	http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who := r.URL.Query().Get("who")
		id := rand.Text()
		boundary := rand.Text()
		msg := strings.Join([]string{
			"From: Booking <bookings@example.com>",
			"To: " + who + "@example.com",
			"Subject: " + subject,
			"Date: " + time.Now().Format(time.RFC1123Z),
			"Message-ID: <" + id + "@example.com>",
			"X-Sent-Via: " + addr,
			"MIME-Version: 1.0",
			"Content-Type: multipart/mixed; boundary=" + boundary,
			"",
			"--" + boundary,
			"Content-Type: text/plain; charset=utf-8",
			"",
			"Hi " + who + ", your booking is confirmed.",
			"--" + boundary,
			"Content-Type: text/calendar; name=booking.ics",
			"Content-Disposition: attachment; filename=booking.ics",
			"Content-Transfer-Encoding: base64",
			"",
			base64.StdEncoding.EncodeToString([]byte("BEGIN:VCALENDAR\r\nSUMMARY:" + who + "\r\nEND:VCALENDAR\r\n")),
			"--" + boundary + "--",
			"",
		}, "\r\n")
		auth := smtp.PlainAuth("", "app", "secret", os.Getenv("SMTP_HOST"))
		if err := smtp.SendMail(addr, auth, "bookings@example.com", []string{who + "@example.com", "audit@example.com"}, []byte(msg)); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		fmt.Fprintln(w, "booked", who)
	}))
}
`

func TestSMTPFromGo(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("a non-Node app needs a Unix socket, and the native and kernel shims cover macOS and Linux")
	}
	if err := shim.KernelAvailable(); runtime.GOOS == "linux" && err != nil {
		if os.Getenv("CI") == "" {
			t.Skip(err)
		}
		t.Fatal(err)
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not installed")
	}
	build := func(source, dir string) {
		t.Helper()
		src := t.TempDir()
		for name, data := range map[string]string{"main.go": source, "go.mod": "module app\n\ngo 1.24\n"} {
			if err := os.WriteFile(filepath.Join(src, name), []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command(goBin, "build", "-o", filepath.Join(dir, "app"), ".")
		cmd.Dir = src
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=-mod=mod")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	root := t.TempDir()
	app, changed := filepath.Join(root, "app"), filepath.Join(root, "changed")
	for dir, source := range map[string]string{
		app:     goSMTPApp,
		changed: strings.Replace(goSMTPApp, `"Booking confirmed"`, `"Your booking is confirmed"`, 1),
	} {
		smtpProject(t, dir, []string{"./app"}, map[string]any{"log": "APP_READY"}, map[string]string{})
		build(source, dir)
	}
	checkSMTPLoop(t, app, changed, "subject")
}

var smtpBackend = backend{"sqlite", "doppel.smtp.json"}

func mailCalls(t *testing.T, r runOut) []record.Call {
	t.Helper()
	return serviceCalls(t, filepath.Join(r.Dir, "calls.jsonl"), "mail")
}

func TestSMTPFromNode(t *testing.T) {
	t.Parallel()
	e := newEnv(t, smtpBackend)
	e.snapshot("base")
	for _, f := range []string{"a", "b", "c"} {
		e.fork("base", f)
	}
	a := e.run("a", "")
	e.run("b", "")
	e.run("c", appCopy(t, "src/server.ts", `"Booking confirmed"`, `"Your booking is confirmed"`))
	if len(a.Blocked) != 0 {
		t.Fatalf("blocked %v", a.Blocked)
	}
	calls := mailCalls(t, a)
	if len(calls) != 3 {
		t.Fatalf("want the welcome, confirmation and refund emails: %+v", calls)
	}
	for _, c := range calls {
		if c.Method != "SMTP" || c.Path != "DATA" || c.Status != 250 {
			t.Fatalf("mail call: %+v", c)
		}
	}
	if d := e.diff("a", "b"); !d.Equal {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}
	d := e.diff("a", "c")
	if d.Equal || len(d.Emails) != 1 || len(d.Calls) != 0 || len(d.Responses) != 0 || len(d.Database) != 0 || len(d.Files) != 0 {
		t.Fatalf("the changed subject must show as one emails entry and nothing else: %+v", d)
	}
	if fields, _ := json.Marshal(d.Emails[0]["fields"]); d.Emails[0]["change"] != "changed" || !strings.Contains(string(fields), `"subject"`) {
		t.Fatalf("emails entry: %+v", d.Emails[0])
	}
}

func TestSMTPAndResendSendTheSameEmails(t *testing.T) {
	t.Parallel()
	resend := sharedSnapshot(t, backends[0])
	viaResend := resend.run(resend.fork("base", forkName(t, "resend")).Name, "")
	e := newEnv(t, smtpBackend)
	e.snapshot("base")
	viaSMTP := e.run(e.fork("base", "smtp").Name, "")
	byRole := func(r runOut) []record.Call {
		var ids map[string]any
		lines := strings.Split(strings.TrimSpace(r.Output), "\n")
		if err := json.Unmarshal([]byte(lines[len(lines)-1]), &ids); err != nil {
			t.Fatalf("scenario output: %v: %s", err, r.Output)
		}
		b, _ := json.Marshal(mailCalls(t, r))
		for _, role := range []string{"user", "booking"} {
			b = []byte(strings.ReplaceAll(string(b), ids[role].(string), "<"+role+">"))
		}
		var calls []record.Call
		if err := json.Unmarshal(b, &calls); err != nil {
			t.Fatal(err)
		}
		return calls
	}
	a, b := byRole(viaResend), byRole(viaSMTP)
	if len(b) != 3 {
		t.Fatalf("want three emails: %+v", b)
	}
	r := diff.Compare(&diff.Side{Name: "resend", Calls: a}, &diff.Side{Name: "smtp", Calls: b}, nil)
	if len(r.Emails) != 0 || len(r.Calls) != 0 {
		t.Fatalf("emails %+v calls %+v", r.Emails, r.Calls)
	}
}

func TestSMTPEnvelopeFromNodemailer(t *testing.T) {
	t.Parallel()
	const send = "sendMail({ from: mailFrom, to, subject, text })"
	withEnvelope := func(rcpts string) string {
		return appCopy(t, "src/server.ts", send, `sendMail({ from: mailFrom, to: [to, "Office <Office@example.com>"], subject, text, envelope: { from: mailFrom, to: `+rcpts+` } })`)
	}
	e := newEnv(t, smtpBackend)
	both, one := withEnvelope(`[to, "office@example.com"]`), withEnvelope(`[to]`)
	e.snapshot("base")
	for fork, code := range map[string]string{"a": both, "b": one, "c": one} {
		e.fork("base", fork)
		e.run(fork, code)
	}
	if d := e.diff("b", "c"); !d.Equal {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}
	d := e.diff("a", "b")
	if len(d.Emails) != 3 || len(d.Calls) != 0 || len(d.Responses) != 0 || len(d.Database) != 0 || len(d.Files) != 0 {
		t.Fatalf("leaving the office out of the envelope must show in every email and nowhere else: %+v", d)
	}
	for _, em := range d.Emails {
		if fields, _ := json.Marshal(em["fields"]); em["change"] != "changed" || string(fields) != `[{"a":null,"b":"office@example.com","path":"not_sent_to[0]"}]` {
			t.Fatalf("emails entry: %+v", em)
		}
	}
	saved, _ := e.doppel("diff", "a", "b")
	e.ok(nil, "diff", "a", "b", "--expect", expectFile(t, saved))
}
