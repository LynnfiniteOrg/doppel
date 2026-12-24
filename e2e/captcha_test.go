package e2e

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func captchaTrace(t *testing.T, r runOut) []string {
	t.Helper()
	var out []string
	for _, c := range serviceCalls(t, filepath.Join(r.Dir, "calls.jsonl"), "captcha") {
		req, _ := c.Request.(map[string]any)
		if _, ok := req["secret"]; ok {
			t.Fatalf("the secret was recorded: %+v", c)
		}
		resp, _ := c.Response.(map[string]any)
		line := c.Path + " " + req["response"].(string) + " " + strconv.Itoa(c.Status)
		if resp["success"] == true {
			line += " pass"
		} else {
			for _, code := range resp["error-codes"].([]any) {
				line += " " + code.(string)
			}
		}
		out = append(out, line)
	}
	return out
}

func TestCaptchaFake(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.captcha.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "captcha", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")
	want := strings.Join([]string{
		"/turnstile/v0/siteverify browser-token-1?action=signup&cdata=form-1 200 pass",
		"/recaptcha/api/siteverify browser-token-2?action=signup 200 pass",
		"/siteverify browser-token-3 200 pass",
		"/turnstile/v0/siteverify doppel-invalid 200 invalid-input-response",
		"/recaptcha/api/siteverify doppel-low-score?action=signup 200 pass",
		"/siteverify doppel-expired 200 expired-input-response",
	}, "\n")
	for _, r := range []runOut{a, other} {
		if got := strings.Join(captchaTrace(t, r), "\n"); got != want {
			t.Fatalf("fork %s verified\n%s\nwant\n%s", r.Fork, got, want)
		}
		for _, w := range []string{
			`turnstile browser-token-1?action=signup&cdata=form-1 201 {"id":1}`,
			`hcaptcha browser-token-3 201 {"id":3}`,
			`recaptcha doppel-low-score?action=signup 403 {"error":"captcha failed","reason":[],"score":0.1}`,
			`hcaptcha doppel-expired 403 {"error":"captcha failed","reason":["expired-input-response"]}`,
		} {
			if !strings.Contains(r.Output, w) {
				t.Fatalf("fork %s output lacks %s:\n%s", r.Fork, w, r.Output)
			}
		}
	}
	if d := e.diff(a.Fork, other.Fork); !d.Equal {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}

	formData := fixtureApp(t, "captcha", "captcha/server.mjs", `      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ secret: process.env.TURNSTILE_SECRET, response: token, remoteip: ip }),`,
		`      body: Object.entries({ secret: process.env.TURNSTILE_SECRET, response: token, remoteip: ip })
        .reduce((form, [k, v]) => (form.append(k, v), form), new FormData()),`)
	form, formAgain := e.run(e.fork("base", "form").Name, formData), e.run(e.fork("base", "form-again").Name, formData)
	if got := strings.Join(captchaTrace(t, form), "\n"); got != want {
		t.Fatalf("with FormData verified\n%s\nwant\n%s", got, want)
	}
	for _, fork := range []string{formAgain.Fork, a.Fork} {
		if d := e.diff(form.Fork, fork); !d.Equal {
			t.Fatalf("FormData must give an empty diff against %s: %+v", fork, d)
		}
	}

	skip := fixtureApp(t, "captcha", "captcha/server.mjs", "const check = await verify(provider, token);", "const check = { ok: true };")
	c := e.run(e.fork("base", "c").Name, skip)
	d := e.diff(a.Fork, c.Fork)
	if d.Equal || len(d.Calls) != 6 || len(d.Database) == 0 || len(d.Responses) == 0 {
		t.Fatalf("an app that stops verifying must show in the diff: %+v", d)
	}
	for _, call := range d.Calls {
		if call["change"] != "only_in_a" {
			t.Fatalf("calls: %+v", d.Calls)
		}
	}

	action := fixtureApp(t, "captcha", "captcha/server.mjs", `const ACTION = "signup";`, `const ACTION = "register";`)
	r := e.run(e.fork("base", "d").Name, action)
	d = e.diff(a.Fork, r.Fork)
	if d.Equal || len(d.Calls) != 0 || len(d.Database) == 0 || len(d.Responses) == 0 {
		t.Fatalf("a different action must show in the diff: %+v", d)
	}
	report, _ := e.doppel("diff", a.Fork, r.Fork)
	if !strings.Contains(string(report), "captcha failed") {
		t.Fatalf("the diff lacks the turned-away signups:\n%s", report)
	}
}
