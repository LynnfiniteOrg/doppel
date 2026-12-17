package e2e

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestGitHubSignIn(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.github.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "github", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")

	signIn := strings.Join([]string{
		"GET /login/oauth/authorize 302",
		"POST /login/oauth/access_token 200",
		"GET /api/v3/user 200",
		"GET /api/v3/user/emails 200",
		"GET /api/v3/user/orgs 200",
		"GET /api/v3/user/teams 200",
	}, "\n")
	for _, r := range []runOut{a, other} {
		trace := strings.Join(serviceTrace(t, r, "github"), "\n")
		if !strings.HasPrefix(trace, "GET /api/v3/user 200\n"+signIn) || strings.Count(trace, signIn) != 3 ||
			strings.Count(trace, "POST /_doppel/next-sign-in 200\nGET /login/oauth/authorize 302") != 2 {
			t.Fatalf("fork %s: GitHub calls\n%s", r.Fork, trace)
		}
		for _, w := range []string{
			`sync 200 [{"login":"bob","profile_url":"http://doppel-fake-github/bob","scope":"read:org,read:user,user:email"}]`,
			`callback 200 {"id":2,"github_id":1,"login":"ada","name":"Ada Lovelace","email":"ada@example.com","orgs":"analytical,engines","teams":"analytical/core","profile_url":"http://doppel-fake-github/ada"}`,
			`callback 200 {"id":1,"github_id":2,"login":"bob","name":"bob","email":"bob@example.com","orgs":"","teams":"","profile_url":"http://doppel-fake-github/bob"}`,
			`callback 401 {"error":"sign-in failed: access_denied"}`,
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
	tokens := func(fork string) string {
		var out []string
		for _, table := range e.dump(filepath.Join(e.store, "forks", fork, "state")) {
			if table.Name == "sessions" {
				for _, row := range table.Rows {
					out = append(out, row["access_token"].(string))
				}
			}
		}
		if len(out) < 3 {
			t.Fatalf("fork %s: %d sessions", fork, len(out))
		}
		return strings.Join(out, ",")
	}
	if tokens(a.Fork) != tokens(other.Fork) {
		t.Fatal("the forks stored different access tokens")
	}

	changed := fixtureApp(t, "github", "github/server.mjs", "name: profile.name ?? profile.login", "name: profile.login")
	c := e.run(e.fork("base", "c").Name, changed)
	d := e.diff(a.Fork, c.Fork)
	if d.Equal || len(d.Database) == 0 || len(d.Responses) == 0 {
		t.Fatalf("a different name mapping must show in the diff: %+v", d)
	}
	report, _ := e.doppel("diff", a.Fork, c.Fork)
	if !strings.Contains(string(report), "Ada Lovelace") {
		t.Fatalf("the diff lacks the name:\n%s", report)
	}
}
