package e2e

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestOIDCSignIn(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.oidc.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "oidc", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")

	signIn := strings.Join([]string{
		"GET /authorize 302",
		"POST /token 200",
		"GET /userinfo 200",
	}, "\n")
	for _, r := range []runOut{a, other} {
		trace := strings.Join(serviceTrace(t, r, "oidc"), "\n")
		for _, w := range []string{
			"GET /.well-known/openid-configuration 200\nGET /jwks 200\nPOST /token 200\nGET /userinfo 200\n" + signIn,
			"POST /token 200\nGET /userinfo 200",
			"GET /authorize 200\nPOST /token 200\nGET /userinfo 200",
			"POST /_doppel/next-sign-in 200\n" + signIn,
			"POST /_doppel/next-sign-in 200\nGET /authorize 302\nPOST /revoke 200\nGET /end_session 302",
		} {
			if !strings.Contains(trace, w) {
				t.Fatalf("fork %s: OIDC calls\n%s\nlack\n%s", r.Fork, trace, w)
			}
		}
		for _, w := range []string{
			`revalidate 200 [{"iss":"http://doppel-fake-oidc","sub":"bob-2","email":"bob@example.com","access_token":"at_doppel00000000000002"}]`,
			`callback 200 {"id":2,"iss":"http://doppel-fake-oidc","sub":"ada-1","email":"ada@example.com","name":"Ada Lovelace","groups_":"admins"}`,
			`refresh 200 {"access_token":"at_doppel00000000000004"`,
			`"iss":"http://doppel-fake-oidc","sub":"ada-1","scope":"openid profile email offline_access"}`,
			`callback 200 {"id":1,"iss":"http://doppel-fake-oidc","sub":"bob-2","email":"bob@example.com","name":"Bob","groups_":""}`,
			`callback 401 {"error":"sign-in failed: access_denied"}`,
			`logged-out 200 {"signed_out":true,"state":"bye"}`,
			`me 401 {"error":"not signed in"}`,
		} {
			if !strings.Contains(r.Output, w) {
				t.Fatalf("fork %s output lacks %s:\n%s", r.Fork, w, r.Output)
			}
		}
	}
	if d := e.diff(a.Fork, other.Fork); !d.Equal || len(d.Database) != 0 || len(d.Calls) != 0 || len(d.Responses) != 0 {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}
	stored := func(fork string) string {
		var out []string
		for _, table := range e.dump(filepath.Join(e.store, "forks", fork, "state")) {
			for _, row := range table.Rows {
				switch table.Name {
				case "sessions":
					tok, _ := row["id_token"].(string)
					if tok == "" {
						t.Fatalf("fork %s: a session without its ID token: %v", fork, row)
					}
					out = append(out, tok)
				case "users":
					if row["iss"] != "http://doppel-fake-oidc" {
						t.Fatalf("fork %s: users.iss %v", fork, row["iss"])
					}
				}
			}
		}
		if len(out) < 3 {
			t.Fatalf("fork %s: %d sessions", fork, len(out))
		}
		return strings.Join(out, "\n")
	}
	if stored(a.Fork) != stored(other.Fork) {
		t.Fatal("the forks stored different ID tokens")
	}

	changed := fixtureApp(t, "oidc", "oidc/server.mjs", `"openid profile email offline_access"`, `"openid email offline_access"`)
	c := e.run(e.fork("base", "c").Name, changed)
	d := e.diff(a.Fork, c.Fork)
	if d.Equal || len(d.Database) == 0 || len(d.Calls) == 0 || len(d.Responses) == 0 {
		t.Fatalf("a different scope must show in the diff: %+v", d)
	}
	report, _ := e.doppel("diff", a.Fork, c.Fork)
	for _, w := range []string{"Ada Lovelace", "openid email offline_access"} {
		if !strings.Contains(string(report), w) {
			t.Fatalf("the diff lacks %q:\n%s", w, report)
		}
	}
}
