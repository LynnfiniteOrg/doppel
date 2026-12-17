package github

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

var clock = time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)

type rig struct {
	t     *testing.T
	f     *Fake
	rec   *record.Recorder
	file  string
	calls string
}

func newRig(t *testing.T, cfg *Config, file string) *rig {
	t.Helper()
	dir := t.TempDir()
	if file == "" {
		file = filepath.Join(dir, "github.json")
	}
	if cfg == nil {
		cfg = &Config{}
	}
	if err := cfg.Check(nil); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(dir, "calls.jsonl")
	rec, err := record.Create(calls)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rec.Close() })
	f, err := New(file, cfg, func() time.Time { return clock }, rec, record.NewActivity())
	if err != nil {
		t.Fatal(err)
	}
	f.SetBaseURL("http://gh.test")
	return &rig{t: t, f: f, rec: rec, file: file, calls: calls}
}

func (g *rig) finish() []record.Call {
	g.t.Helper()
	if err := g.f.Close(); err != nil {
		g.t.Fatal(err)
	}
	g.rec.Close()
	calls, err := record.Load(g.calls)
	if err != nil {
		g.t.Fatal(err)
	}
	return calls
}

func (g *rig) do(method, target, body string, header map[string]string) *http.Response {
	g.t.Helper()
	r := httptest.NewRequest(method, "http://gh.test"+target, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	g.f.ServeHTTP(w, r)
	return w.Result()
}

func read(t *testing.T, res *http.Response) string {
	t.Helper()
	b, _ := io.ReadAll(res.Body)
	return string(b)
}

func (g *rig) authorize(query string) url.Values {
	g.t.Helper()
	res := g.do("GET", "/login/oauth/authorize?"+query, "", nil)
	if res.StatusCode != 302 {
		g.t.Fatalf("authorize: %d %s", res.StatusCode, read(g.t, res))
	}
	u, err := url.Parse(res.Header.Get("Location"))
	if err != nil {
		g.t.Fatal(err)
	}
	return u.Query()
}

func (g *rig) token(code string, accept string) (int, string) {
	g.t.Helper()
	h := map[string]string{}
	if accept != "" {
		h["Accept"] = accept
	}
	res := g.do("POST", "/login/oauth/access_token", "client_id=app&client_secret=s3cret&code="+code, h)
	return res.StatusCode, read(g.t, res)
}

func TestWebFlowFormAndJSON(t *testing.T) {
	g := newRig(t, nil, "")
	q := g.authorize("client_id=app&redirect_uri=http://app.test/cb&scope=user:email%20read:user&state=xyz")
	if q.Get("state") != "xyz" || q.Get("code") != "doppel00000000000001" {
		t.Fatalf("redirect query: %v", q)
	}
	status, body := g.token(q.Get("code"), "")
	if status != 200 || body != "access_token=gho_doppel000000000000000000000000000001&scope=read%3Auser%2Cuser%3Aemail&token_type=bearer" {
		t.Fatalf("form token: %d %s", status, body)
	}
	if _, body := g.token(q.Get("code"), "application/json"); !strings.Contains(body, `"error":"bad_verification_code"`) {
		t.Fatalf("reused code: %s", body)
	}
	q = g.authorize("client_id=app&redirect_uri=http://app.test/cb")
	_, body = g.token(q.Get("code"), "application/json")
	var tok map[string]string
	if err := json.Unmarshal([]byte(body), &tok); err != nil || tok["access_token"] != "gho_doppel000000000000000000000000000002" || tok["token_type"] != "bearer" || tok["scope"] != "" {
		t.Fatalf("json token: %s", body)
	}
	q = g.authorize("client_id=app&redirect_uri=http://app.test/cb&scope=repo")
	if _, body := g.token(q.Get("code"), "application/xml"); body != "<OAuth><access_token>gho_doppel000000000000000000000000000003</access_token><scope>repo</scope><token_type>bearer</token_type></OAuth>" {
		t.Fatalf("xml token: %s", body)
	}
	calls := g.finish()
	if len(calls) != 7 {
		t.Fatalf("calls: %d", len(calls))
	}
	if req := calls[1].Request.(map[string]any); req["client_secret"] != "[redacted]" {
		t.Fatalf("the secret must not be recorded: %v", req)
	}
}

func TestUserAPI(t *testing.T) {
	cfg := &Config{Users: []User{{
		Login: "ada", Name: "Ada Lovelace", Email: "ada@example.com",
		Emails: []Email{{Email: "ada@example.com", Verified: true, Visibility: "public"}, {Email: "ada@work.example", Verified: true}},
		Orgs:   []Org{{Login: "analytical", Description: "Engines"}, {Login: "secret-society", Private: true}},
		Teams:  []Team{{Org: "analytical", Slug: "core", Permission: "admin"}},
		Fields: map[string]any{"company": "Analytical Engines"},
	}}}
	g := newRig(t, cfg, "")
	q := g.authorize("client_id=app&redirect_uri=http://app.test/cb&scope=read:user,user:email")
	_, body := g.token(q.Get("code"), "application/json")
	var tok map[string]string
	json.Unmarshal([]byte(body), &tok)
	auth := map[string]string{"Authorization": "token " + tok["access_token"]}

	res := g.do("GET", "/user", "", auth)
	var user map[string]any
	json.Unmarshal([]byte(read(t, res)), &user)
	if res.StatusCode != 200 || user["login"] != "ada" || user["id"] != 1.0 || user["name"] != "Ada Lovelace" ||
		user["company"] != "Analytical Engines" || user["node_id"] != "MDQ6VXNlcjE=" || user["created_at"] != "2026-01-05T09:00:00Z" ||
		user["url"] != "http://gh.test/users/ada" || user["plan"] != nil {
		t.Fatalf("/user: %d %v", res.StatusCode, user)
	}
	if res.Header.Get("X-OAuth-Scopes") != "read:user, user:email" || res.Header.Get("X-RateLimit-Remaining") != "4999" {
		t.Fatalf("headers: %v", res.Header)
	}

	res = g.do("GET", "/api/v3/user/emails", "", map[string]string{"Authorization": "Bearer " + tok["access_token"]})
	var emails []map[string]any
	json.Unmarshal([]byte(read(t, res)), &emails)
	if len(emails) != 2 || emails[0]["primary"] != true || emails[1]["visibility"] != nil || emails[1]["primary"] != false {
		t.Fatalf("emails: %v", emails)
	}

	res = g.do("GET", "/user/orgs", "", auth)
	var orgs []map[string]any
	json.Unmarshal([]byte(read(t, res)), &orgs)
	if len(orgs) != 1 || orgs[0]["login"] != "analytical" || orgs[0]["id"] != 1001.0 {
		t.Fatalf("orgs: %v", orgs)
	}
	if res := g.do("GET", "/user/teams", "", auth); res.StatusCode != 404 || res.Header.Get("X-Accepted-OAuth-Scopes") == "" {
		t.Fatalf("teams without read:org: %d", res.StatusCode)
	}

	q = g.authorize("client_id=app&redirect_uri=http://app.test/cb&scope=read:org")
	_, body = g.token(q.Get("code"), "application/json")
	json.Unmarshal([]byte(body), &tok)
	auth = map[string]string{"Authorization": "token " + tok["access_token"]}
	res = g.do("GET", "/user/orgs?per_page=1", "", auth)
	json.Unmarshal([]byte(read(t, res)), &orgs)
	if len(orgs) != 1 || !strings.Contains(res.Header.Get("Link"), `page=2&per_page=1>; rel="next"`) {
		t.Fatalf("paged orgs: %v %s", orgs, res.Header.Get("Link"))
	}
	res = g.do("GET", "/user/teams", "", auth)
	var teams []map[string]any
	json.Unmarshal([]byte(read(t, res)), &teams)
	if len(teams) != 1 || teams[0]["slug"] != "core" || teams[0]["permission"] != "admin" ||
		teams[0]["organization"].(map[string]any)["login"] != "analytical" {
		t.Fatalf("teams: %v", teams)
	}
	if res := g.do("GET", "/user/emails", "", auth); res.StatusCode != 404 {
		t.Fatalf("emails without scope: %d", res.StatusCode)
	}
}

func TestErrorsAndStrays(t *testing.T) {
	g := newRig(t, &Config{Clients: []Client{{ClientID: "app", ClientSecret: "s3cret", RedirectURIs: []string{"/auth/callback"}}}}, "")
	q := g.authorize("client_id=app&redirect_uri=http://127.0.0.1:5000/pfx/auth/callback")
	if q.Get("code") == "" {
		t.Fatalf("code: %v", q)
	}
	if res := g.do("GET", "/login/oauth/authorize?client_id=app&redirect_uri=http://evil.test/x", "", nil); res.StatusCode != 400 {
		t.Fatalf("bad redirect_uri: %d", res.StatusCode)
	}
	if res := g.do("GET", "/login/oauth/authorize?client_id=other", "", nil); res.StatusCode != 404 {
		t.Fatalf("unknown client: %d", res.StatusCode)
	}
	res := g.do("POST", "/login/oauth/access_token", "client_id=app&client_secret=wrong&code="+q.Get("code"), map[string]string{"Accept": "application/json"})
	if body := read(t, res); res.StatusCode != 200 || !strings.Contains(body, `"error":"incorrect_client_credentials"`) || !strings.Contains(body, "error_uri") {
		t.Fatalf("wrong secret: %d %s", res.StatusCode, body)
	}
	res = g.do("POST", "/login/oauth/access_token", "client_id=app&client_secret=s3cret&grant_type=refresh_token&refresh_token=x", nil)
	if body := read(t, res); !strings.HasPrefix(body, "error=unsupported_grant_type") {
		t.Fatalf("refresh: %s", body)
	}
	if res := g.do("GET", "/user", "", map[string]string{"Authorization": "token nope"}); res.StatusCode != 401 || !strings.Contains(read(t, res), "Bad credentials") {
		t.Fatalf("bad token: %d", res.StatusCode)
	}
	res = g.do("GET", "/repos/ada/engine", "", map[string]string{"Authorization": "token nope"})
	if body := read(t, res); res.StatusCode != 404 || !strings.Contains(body, "doppel's fake GitHub does not support GET /repos/ada/engine") {
		t.Fatalf("unsupported: %d %s", res.StatusCode, body)
	}
	g.do("GET", "/user", "", nil)
	g.do("GET", "/", "", nil)
	if g.rec.Strays() != 2 {
		t.Fatalf("strays: %d", g.rec.Strays())
	}
	if calls := g.finish(); len(calls) != 7 {
		t.Fatalf("calls: %d", len(calls))
	}
}

func TestChoosingTheUser(t *testing.T) {
	cfg := &Config{Users: []User{{Login: "ada"}, {Login: "bob", Email: "bob@example.com"}}}
	g := newRig(t, cfg, "")
	login := func(query string) string {
		q := g.authorize("client_id=app&redirect_uri=http://app.test/cb&" + query)
		_, body := g.token(q.Get("code"), "application/json")
		var tok map[string]string
		json.Unmarshal([]byte(body), &tok)
		var u map[string]any
		json.Unmarshal([]byte(read(t, g.do("GET", "/user", "", map[string]string{"Authorization": "token " + tok["access_token"]}))), &u)
		return u["login"].(string)
	}
	if got := login(""); got != "ada" {
		t.Fatalf("default: %s", got)
	}
	if got := login("login=bob"); got != "bob" {
		t.Fatalf("login=bob: %s", got)
	}
	if res := g.do("POST", ControlPath, `{"user":"bob"}`, nil); res.StatusCode != 200 {
		t.Fatalf("control: %d %s", res.StatusCode, read(t, res))
	}
	if got := login(""); got != "bob" {
		t.Fatalf("next user: %s", got)
	}
	if got := login(""); got != "ada" {
		t.Fatalf("the choice is for one sign-in: %s", got)
	}
	g.do("POST", ControlPath, `{"error":"access_denied"}`, nil)
	q := g.authorize("client_id=app&redirect_uri=http://app.test/cb&state=s1")
	if q.Get("error") != "access_denied" || q.Get("state") != "s1" || q.Get("code") != "" {
		t.Fatalf("denied: %v", q)
	}
	if res := g.do("POST", ControlPath, `{"user":"carol"}`, nil); res.StatusCode != 422 {
		t.Fatalf("unknown user: %d", res.StatusCode)
	}
	g.finish()
}

func TestPKCEAndStateCarriesOver(t *testing.T) {
	g := newRig(t, nil, "")
	sum := sha256.Sum256([]byte("verifier-verifier-verifier-verifier-verifier"))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	q := g.authorize("client_id=app&redirect_uri=http://app.test/cb&code_challenge=" + challenge + "&code_challenge_method=S256")
	res := g.do("POST", "/login/oauth/access_token", "client_id=app&client_secret=x&code="+q.Get("code")+"&code_verifier=wrong", nil)
	if body := read(t, res); !strings.Contains(body, "bad_verification_code") {
		t.Fatalf("wrong verifier: %s", body)
	}
	res = g.do("POST", "/login/oauth/access_token", "client_id=app&client_secret=x&code="+q.Get("code")+"&code_verifier=verifier-verifier-verifier-verifier-verifier", nil)
	if body := read(t, res); !strings.HasPrefix(body, "access_token=gho_doppel") {
		t.Fatalf("verifier: %s", body)
	}
	if res := g.do("GET", "/login/oauth/authorize?client_id=app&redirect_uri=http://app.test/cb&code_challenge=x&code_challenge_method=plain", "", nil); !strings.Contains(res.Header.Get("Location"), "error=invalid_request") {
		t.Fatalf("plain: %s", res.Header.Get("Location"))
	}
	file := g.file
	g.finish()
	g2 := newRig(t, nil, file)
	if q := g2.authorize("client_id=app&redirect_uri=http://app.test/cb"); q.Get("code") != "doppel00000000000002" {
		t.Fatalf("counter after reload: %v", q)
	}
	if res := g2.do("GET", "/user", "", map[string]string{"Authorization": "token gho_doppel000000000000000000000000000001"}); res.StatusCode != 200 {
		t.Fatalf("saved token: %d", res.StatusCode)
	}
	g2.finish()
}

func TestConfigCheck(t *testing.T) {
	for _, c := range []Config{
		{Users: []User{{Login: ""}}},
		{Users: []User{{Login: "a"}, {Login: "A"}}},
		{Users: []User{{Login: "a", Teams: []Team{{Org: "x", Slug: "y"}}}}},
		{Users: []User{{Login: "a", Emails: []Email{{Email: "a@x", Visibility: "secret"}}}}},
		{Clients: []Client{{ClientID: ""}}},
	} {
		if err := c.Check(nil); err == nil || !strings.HasPrefix(err.Error(), "fakes.github.") {
			t.Errorf("%+v: %v", c, err)
		}
	}
	c := Config{}
	if err := c.Check(nil); err != nil || c.Users[0].Login != "doppel-user" || !c.Users[0].Emails[0].Primary {
		t.Fatalf("default: %v %+v", err, c)
	}
}
