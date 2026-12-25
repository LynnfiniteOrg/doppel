package e2e

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestReportsHideLogins(t *testing.T) {
	t.Parallel()
	const tokens, reset = `{ ana: "madeUpAna7sQpX3bLm9", ben: "madeUpBen4nHc6TyD1f" }`, `"madeUpReset+5/kWz8=="`
	app := fixtureApp(t, "logins", "", "", "")
	swapped := fixtureApp(t, "logins", "logins/server.mjs", tokens, `{ ana: "madeUpBen4nHc6TyD1f", ben: "madeUpAna7sQpX3bLm9" }`)
	resetChanged := fixtureApp(t, "logins", "logins/server.mjs", reset, `"madeUpOther+6/mXa9=="`)
	e := &env{t: t, b: backend{"sqlite", "doppel.logins.json"}, app: app, store: filepath.Join(t.TempDir(), "store")}
	if same := e.check(0, "--code", app); same.Changed {
		t.Fatalf("the same code must give an empty diff: %+v", same.Diff)
	}

	data, code := e.doppel("check", "--code", swapped)
	if code != 1 || !strings.Contains(string(data), "madeUpAna7sQpX3bLm9") || !strings.Contains(string(data), "ana-made-up-pw1") {
		t.Fatalf("JSON keeps every value: exit %d\n%s", code, data)
	}
	var report map[string]any
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"text", "markdown"} {
		out, code := e.checkText("--code", swapped, "--format", format)
		if code != 1 {
			t.Fatalf("%s: exit %d\n%s", format, code, out)
		}
		if strings.Contains(strings.ToLower(out), "madeup") || strings.Contains(out, "made-up-pw") {
			t.Fatalf("%s shows a login:\n%s", format, out)
		}
		if strings.Contains(out, "[token 3]") || strings.Contains(out, "spelling") {
			t.Fatalf("%s: two tokens need two labels everywhere:\n%s", format, out)
		}
		for _, want := range []string{
			"-ana: Set-Cookie: sid=[token 1]; Path=/; HttpOnly\n-ben: Set-Cookie: sid=[token 2]; Path=/; HttpOnly\n",
			"+ana: Set-Cookie: sid=[token 2]; Path=/; HttpOnly\n+ben: Set-Cookie: sid=[token 1]; Path=/; HttpOnly\n",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("%s: want %q in\n%s", format, want, out)
			}
		}
	}

	out, _ := e.checkText("--code", swapped)
	for _, want := range []string{`response.token: "[token 1]" -> "[token 2]"`, `response.token: "[token 2]" -> "[token 1]"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("want %q in\n%s", want, out)
		}
	}
	md, _ := e.checkText("--code", swapped, "--format", "markdown")
	if !strings.Contains(md, "ord_20260105_0042") {
		t.Fatalf("an order number was hidden:\n%s", md)
	}
	mail, code := e.checkText("--code", resetChanged)
	if code != 1 || !strings.Contains(mail, "-open https://app.example.com/reset?token=[token 1]&lang=en\n+open https://app.example.com/reset?token=[token 2]&lang=en\n") || strings.Contains(mail, "madeUp") {
		t.Fatalf("the e-mailed link: exit %d\n%s", code, mail)
	}

	keyChanged := fixtureApp(t, "logins", "logins/server.mjs", "\"madeUpSecret-one\";\nconst SEED = \"madeUpKeyA\"", "\"madeUpSecret-two\";\nconst SEED = \"madeUpKeyB\"")
	keyData, code := e.doppel("check", "--code", keyChanged)
	if code != 1 || !strings.Contains(string(keyData), "madeUpSecret-one") || !strings.Contains(string(keyData), "madeUpKeyB1") {
		t.Fatalf("JSON keeps secrets and keys: exit %d\n%s", code, keyData)
	}
	keySaved := expectFile(t, keyData)
	for _, format := range []string{"text", "markdown"} {
		out, code := e.checkText("--code", keyChanged, "--format", format)
		if code != 1 || strings.Contains(out, "madeUp") || strings.Contains(out, "x7Qp") {
			t.Fatalf("%s shows a secret or a key: exit %d\n%s", format, code, out)
		}
		if !strings.Contains(out, " -----BEGIN PRIVATE KEY-----\n-[secret 2]\n+[secret 4]\n -----END PRIVATE KEY-----\n") {
			t.Fatalf("%s: a changed key must show:\n%s", format, out)
		}
		out, code = e.checkText("--code", keyChanged, "--expect", keySaved, "--format", format)
		if code != 0 || strings.Contains(out, "madeUp") {
			t.Fatalf("%s with a saved report: exit %d\n%s", format, code, out)
		}
	}
	keyText, _ := e.checkText("--code", keyChanged)
	if !strings.Contains(keyText, `response.client_secret: "[secret 1]" -> "[secret 3]"`) {
		t.Fatalf("the changed secret:\n%s", keyText)
	}

	saved := expectFile(t, data)
	if ok := e.check(0, "--code", swapped, "--expect", saved); !ok.Expectations.AsExpected {
		t.Fatalf("a saved report no longer approves the change: %+v", ok.Expectations)
	}
	for _, format := range []string{"text", "markdown"} {
		out, code := e.checkText("--code", swapped, "--expect", saved, "--format", format)
		if code != 0 || strings.Contains(out, "madeUp") {
			t.Fatalf("%s with --expect: exit %d\n%s", format, code, out)
		}
		out, code = e.checkText("--code", resetChanged, "--expect", saved, "--format", format)
		if code != 1 || strings.Contains(out, "madeUp") {
			t.Fatalf("%s with an unmet --expect: exit %d\n%s", format, code, out)
		}
	}
}
