package oidc

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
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

const base = StableIssuer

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
		file = filepath.Join(dir, "oidc.json")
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
	f.SetBaseURL(base)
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

func (g *rig) do(method, target, body string, header map[string]string) (*http.Response, string) {
	g.t.Helper()
	r := httptest.NewRequest(method, base+target, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	g.f.ServeHTTP(w, r)
	res := w.Result()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

func (g *rig) authorize(query string) url.Values {
	g.t.Helper()
	res, body := g.do("GET", "/authorize?"+query, "", nil)
	if res.StatusCode != 302 {
		g.t.Fatalf("authorize: %d %s", res.StatusCode, body)
	}
	u, _ := url.Parse(res.Header.Get("Location"))
	return u.Query()
}

func (g *rig) tokenJSON(body string, header map[string]string) (int, map[string]any) {
	g.t.Helper()
	res, b := g.do("POST", "/token", body, header)
	var m map[string]any
	if err := json.Unmarshal([]byte(b), &m); err != nil {
		g.t.Fatalf("token: %d %s", res.StatusCode, b)
	}
	return res.StatusCode, m
}

func basic(id, secret string) map[string]string {
	return map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(id)+":"+url.QueryEscape(secret)))}
}

func verifyWithJWKS(t *testing.T, g *rig, token string) map[string]any {
	t.Helper()
	_, body := g.do("GET", "/jwks", "", nil)
	var set struct {
		Keys []struct{ Kty, Kid, Alg, Use, N, E string }
	}
	if err := json.Unmarshal([]byte(body), &set); err != nil || len(set.Keys) != 1 {
		t.Fatalf("jwks: %s", body)
	}
	k := set.Keys[0]
	parts := strings.Split(token, ".")
	var header map[string]string
	h, _ := base64.RawURLEncoding.DecodeString(parts[0])
	json.Unmarshal(h, &header)
	if k.Kty != "RSA" || k.Alg != "RS256" || header["alg"] != "RS256" || header["kid"] != k.Kid {
		t.Fatalf("key %+v, header %v", k, header)
	}
	n, _ := base64.RawURLEncoding.DecodeString(k.N)
	e, _ := base64.RawURLEncoding.DecodeString(k.E)
	pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatalf("the ID token doesn't verify against the JWKS: %v", err)
	}
	payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims map[string]any
	json.Unmarshal(payload, &claims)
	return claims
}

func TestDiscovery(t *testing.T) {
	g := newRig(t, nil, "")
	_, body := g.do("GET", "/.well-known/openid-configuration", "", nil)
	var d map[string]any
	json.Unmarshal([]byte(body), &d)
	if d["issuer"] != base || d["token_endpoint"] != base+"/token" || d["jwks_uri"] != base+"/jwks" ||
		d["end_session_endpoint"] != base+"/end_session" || d["introspection_endpoint"] != base+"/introspect" {
		t.Fatalf("discovery: %v", d)
	}
	if res, _ := g.do("POST", "/jwks", "", nil); res.StatusCode != 405 {
		t.Fatalf("POST /jwks: %d", res.StatusCode)
	}
	g.finish()
}

func TestCodeFlowWithPKCE(t *testing.T) {
	g := newRig(t, &Config{
		Users:   []User{{Sub: "ada-1", Email: "ada@example.com", Name: "Ada", Claims: map[string]any{"groups": []any{"admins"}, "picture": "http://p"}}},
		Clients: []Client{{ClientID: "app", ClientSecret: "s3cr+t", RedirectURIs: []string{"/cb"}}},
	}, "")
	verifier := "verifier-verifier-verifier-verifier-verifier"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	redirect := "http://127.0.0.1:9000/_doppel/abc/cb"
	q := g.authorize("response_type=code&client_id=app&scope=openid%20email&state=st&nonce=nn&code_challenge=" + challenge +
		"&code_challenge_method=S256&redirect_uri=" + url.QueryEscape(redirect))
	if q.Get("state") != "st" || q.Get("code") != "code_doppel00000000000001" {
		t.Fatalf("redirect: %v", q)
	}
	form := "grant_type=authorization_code&code=" + q.Get("code") + "&redirect_uri=" + url.QueryEscape(redirect)
	if status, m := g.tokenJSON(form+"&code_verifier=wrong", basic("app", "s3cr+t")); status != 400 || m["error"] != "invalid_grant" {
		t.Fatalf("wrong verifier: %d %v", status, m)
	}
	if status, m := g.tokenJSON(form+"&code_verifier="+verifier, basic("app", "nope")); status != 401 || m["error"] != "invalid_client" {
		t.Fatalf("wrong secret: %d %v", status, m)
	}
	status, tok := g.tokenJSON(form+"&code_verifier="+verifier, basic("app", "s3cr+t"))
	if status != 200 || tok["access_token"] != "at_doppel00000000000001" || tok["refresh_token"] != "rt_doppel00000000000001" ||
		tok["token_type"] != "Bearer" || tok["expires_in"] != 3600.0 {
		t.Fatalf("token: %d %v", status, tok)
	}
	claims := verifyWithJWKS(t, g, tok["id_token"].(string))
	if claims["iss"] != base || claims["aud"] != "app" || claims["sub"] != "ada-1" || claims["nonce"] != "nn" ||
		claims["iat"] != float64(clock.Unix()) || claims["exp"] != float64(clock.Add(time.Hour).Unix()) ||
		claims["auth_time"] != float64(clock.Unix()) || claims["email"] != "ada@example.com" || claims["name"] != nil ||
		claims["picture"] != nil || claims["groups"] == nil || claims["at_hash"] != halfHash("at_doppel00000000000001") {
		t.Fatalf("claims: %v", claims)
	}
	if status, m := g.tokenJSON(form+"&code_verifier="+verifier, basic("app", "s3cr+t")); status != 400 || m["error"] != "invalid_grant" {
		t.Fatalf("reuse: %d %v", status, m)
	}
	if res, _ := g.do("GET", "/userinfo", "", map[string]string{"Authorization": "Bearer at_doppel00000000000001"}); res.StatusCode != 401 ||
		!strings.Contains(res.Header.Get("WWW-Authenticate"), `error="invalid_token"`) {
		t.Fatalf("revoked token: %d", res.StatusCode)
	}
	if res, _ := g.do("GET", "/authorize?response_type=code&client_id=app&redirect_uri=http://evil/x", "", nil); res.StatusCode != 400 {
		t.Fatalf("bad redirect: %d", res.StatusCode)
	}
	for _, c := range g.finish() {
		if c.Path == "/token" && c.Status == 200 && c.Request.(map[string]any)["client_secret"] != nil {
			t.Fatalf("basic credentials were recorded: %v", c.Request)
		}
	}
}

func TestPlainPKCEPostAuthFormPostRefreshAndUserinfo(t *testing.T) {
	g := newRig(t, nil, "")
	res, body := g.do("GET", "/authorize?response_type=code&client_id=any&scope=openid+profile+email+offline_access&response_mode=form_post&state=s%26t&code_challenge=plainchallenge&redirect_uri=http://app.test/cb", "", nil)
	if res.StatusCode != 200 || !strings.Contains(body, `action="http://app.test/cb"`) || !strings.Contains(body, `name="state" value="s&amp;t"`) ||
		!strings.Contains(body, `name="code" value="code_doppel00000000000001"`) {
		t.Fatalf("form_post: %d %s", res.StatusCode, body)
	}
	both := "grant_type=authorization_code&code=code_doppel00000000000001&redirect_uri=http://app.test/cb&code_verifier=plainchallenge&client_id=any&client_secret=x"
	if status, m := g.tokenJSON(both, basic("any", "x")); status != 400 || m["error"] != "invalid_request" {
		t.Fatalf("two auth methods: %d %v", status, m)
	}
	status, tok := g.tokenJSON(both, nil)
	if status != 200 {
		t.Fatalf("post auth: %d %v", status, tok)
	}
	if c := verifyWithJWKS(t, g, tok["id_token"].(string)); c["nonce"] != nil || c["name"] != "Doppel User" || c["email_verified"] != true {
		t.Fatalf("claims: %v", c)
	}
	_, body = g.do("GET", "/userinfo", "", map[string]string{"Authorization": "Bearer " + tok["access_token"].(string)})
	if body != `{"email":"doppel-user@example.com","email_verified":true,"name":"Doppel User","sub":"user-1"}` {
		t.Fatalf("userinfo: %s", body)
	}
	status, ref := g.tokenJSON("grant_type=refresh_token&client_id=any&refresh_token="+tok["refresh_token"].(string)+"&scope=openid+email", nil)
	if status != 200 || ref["access_token"] != "at_doppel00000000000002" || ref["refresh_token"] != tok["refresh_token"] || ref["scope"] != "openid email" {
		t.Fatalf("refresh: %d %v", status, ref)
	}
	if c := verifyWithJWKS(t, g, ref["id_token"].(string)); c["name"] != nil || c["auth_time"] != float64(clock.Unix()) {
		t.Fatalf("refreshed claims: %v", c)
	}
	if status, m := g.tokenJSON("grant_type=refresh_token&client_id=any&refresh_token="+tok["refresh_token"].(string)+"&scope=admin", nil); status != 400 || m["error"] != "invalid_scope" {
		t.Fatalf("wider scope: %d %v", status, m)
	}
	_, body = g.do("POST", "/introspect", "client_id=any&token=at_doppel00000000000002", nil)
	if !strings.Contains(body, `"active":true`) || !strings.Contains(body, `"sub":"user-1"`) {
		t.Fatalf("introspect: %s", body)
	}
	if res, _ := g.do("POST", "/revoke", "client_id=any&token="+tok["refresh_token"].(string), nil); res.StatusCode != 200 {
		t.Fatalf("revoke: %d", res.StatusCode)
	}
	if _, body = g.do("POST", "/introspect", "client_id=any&token=at_doppel00000000000002", nil); body != `{"active":false}` {
		t.Fatalf("after revoke: %s", body)
	}
	g.finish()
}

func TestClientCredentialsAndErrors(t *testing.T) {
	g := newRig(t, &Config{Clients: []Client{{ClientID: "svc", ClientSecret: "x"}, {ClientID: "spa"}}}, "")
	status, tok := g.tokenJSON("grant_type=client_credentials&scope=api", basic("svc", "x"))
	if status != 200 || tok["scope"] != "api" || tok["id_token"] != nil || tok["refresh_token"] != nil {
		t.Fatalf("client credentials: %d %v", status, tok)
	}
	if res, _ := g.do("GET", "/userinfo", "", map[string]string{"Authorization": "Bearer " + tok["access_token"].(string)}); res.StatusCode != 401 {
		t.Fatalf("userinfo with a client token: %d", res.StatusCode)
	}
	if status, m := g.tokenJSON("grant_type=client_credentials&client_id=spa", nil); status != 400 || m["error"] != "unauthorized_client" {
		t.Fatalf("public client: %d %v", status, m)
	}
	if status, m := g.tokenJSON("grant_type=password&username=a&password=b", basic("svc", "x")); status != 400 || m["error"] != "unsupported_grant_type" {
		t.Fatalf("password: %d %v", status, m)
	}
	res, body := g.do("POST", "/token", "grant_type=client_credentials", basic("other", "x"))
	if res.StatusCode != 401 || res.Header.Get("WWW-Authenticate") == "" || !strings.Contains(body, "invalid_client") {
		t.Fatalf("unknown client: %d %s", res.StatusCode, body)
	}
	for query, want := range map[string]string{
		"response_type=token":                                            "unsupported_response_type",
		"response_type=code&request=x":                                   "request_not_supported",
		"response_type=code&response_mode=jwt":                           "invalid_request",
		"response_type=code&code_challenge=x&code_challenge_method=S512": "invalid_request",
	} {
		if q := g.authorize("client_id=spa&redirect_uri=http://app.test/cb&state=s&" + query); q.Get("error") != want || q.Get("state") != "s" {
			t.Errorf("%s: %v", query, q)
		}
	}
	g.do("GET", "/", "", nil)
	g.do("POST", "/token", "grant_type=client_credentials", nil)
	g.do("GET", "/userinfo", "", nil)
	if g.rec.Strays() != 3 {
		t.Fatalf("strays: %d", g.rec.Strays())
	}
	if res, body := g.do("GET", "/device", "", map[string]string{"Authorization": "Bearer x"}); res.StatusCode != 404 || !strings.Contains(body, "does not serve GET /device") {
		t.Fatalf("unknown path: %d %s", res.StatusCode, body)
	}
	g.finish()
}

func TestChoosingTheUserAndFailing(t *testing.T) {
	g := newRig(t, &Config{Users: []User{{Email: "ada@example.com"}, {Sub: "bob-2", Email: "bob@example.com"}}}, "")
	who := func(query string) string {
		q := g.authorize("response_type=code&client_id=c&scope=openid&redirect_uri=http://app.test/cb&" + query)
		_, tok := g.tokenJSON("grant_type=authorization_code&client_id=c&redirect_uri=http://app.test/cb&code="+q.Get("code"), nil)
		return verifyWithJWKS(t, g, tok["id_token"].(string))["sub"].(string)
	}
	if s := who(""); s != "user-1" {
		t.Fatalf("default: %s", s)
	}
	if s := who("login_hint=BOB@example.com"); s != "bob-2" {
		t.Fatalf("login_hint: %s", s)
	}
	if res, body := g.do("POST", ControlPath, `{"user":"bob-2"}`, nil); res.StatusCode != 200 {
		t.Fatalf("control: %s", body)
	}
	if s := who(""); s != "bob-2" {
		t.Fatalf("next: %s", s)
	}
	if s := who(""); s != "user-1" {
		t.Fatalf("one sign-in only: %s", s)
	}
	g.do("POST", ControlPath, `{"error":"access_denied"}`, nil)
	if q := g.authorize("response_type=code&client_id=c&redirect_uri=http://app.test/cb&state=z"); q.Get("error") != "access_denied" || q.Get("state") != "z" {
		t.Fatalf("denied: %v", q)
	}
	if q := g.authorize("response_type=code&client_id=c&redirect_uri=http://app.test/cb&login_hint=carol"); q.Get("error") != "invalid_request" {
		t.Fatalf("unknown hint: %v", q)
	}
	for _, body := range []string{`{"user":"carol"}`, `{"error":"nope"}`, `{}`, `{"user":"a","x":1}`} {
		if res, _ := g.do("POST", ControlPath, body, nil); res.StatusCode != 400 {
			t.Errorf("%s: %d", body, res.StatusCode)
		}
	}
	g.finish()
}

func TestEndSession(t *testing.T) {
	g := newRig(t, &Config{Clients: []Client{{ClientID: "app", PostLogoutRedirectURIs: []string{"/bye"}}}}, "")
	q := g.authorize("response_type=code&client_id=app&scope=openid&redirect_uri=http://app.test/cb")
	_, tok := g.tokenJSON("grant_type=authorization_code&client_id=app&redirect_uri=http://app.test/cb&code="+q.Get("code"), nil)
	hint := tok["id_token"].(string)
	res, _ := g.do("GET", "/end_session?id_token_hint="+hint+"&post_logout_redirect_uri="+url.QueryEscape("http://app.test/p/bye")+"&state=q", "", nil)
	if res.StatusCode != 302 || res.Header.Get("Location") != "http://app.test/p/bye?state=q" {
		t.Fatalf("logout: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	if _, body := g.do("POST", "/introspect", "client_id=app&token="+tok["refresh_token"].(string), nil); body != `{"active":false}` {
		t.Fatalf("the session's tokens end with it: %s", body)
	}
	if res, _ := g.do("GET", "/end_session?client_id=app&post_logout_redirect_uri=http://evil/x", "", nil); res.StatusCode != 400 {
		t.Fatalf("unregistered: %d", res.StatusCode)
	}
	if res, _ := g.do("GET", "/end_session?id_token_hint=a.b.c", "", nil); res.StatusCode != 400 {
		t.Fatalf("bad hint: %d", res.StatusCode)
	}
	if res, body := g.do("GET", "/end_session", "", nil); res.StatusCode != 200 || !strings.Contains(body, "signed out") {
		t.Fatalf("no redirect: %d %s", res.StatusCode, body)
	}
	g.finish()
}

func TestStateCarriesOver(t *testing.T) {
	g := newRig(t, nil, "")
	q := g.authorize("response_type=code&client_id=c&scope=openid&redirect_uri=http://app.test/cb")
	_, tok := g.tokenJSON("grant_type=authorization_code&client_id=c&redirect_uri=http://app.test/cb&code="+q.Get("code"), nil)
	file := g.file
	g.finish()

	g2 := newRig(t, nil, file)
	if q := g2.authorize("response_type=code&client_id=c&redirect_uri=http://app.test/cb"); q.Get("code") != "code_doppel00000000000002" {
		t.Fatalf("counters: %v", q)
	}
	if res, body := g2.do("GET", "/userinfo", "", map[string]string{"Authorization": "Bearer " + tok["access_token"].(string)}); res.StatusCode != 200 {
		t.Fatalf("saved access token: %d %s", res.StatusCode, body)
	}
	if res, _ := g2.do("GET", "/end_session?id_token_hint="+tok["id_token"].(string), "", nil); res.StatusCode != 200 {
		t.Fatalf("saved ID token as a hint: %d", res.StatusCode)
	}
	g2.finish()
}

func TestIDTokenIsTheSameEverywhere(t *testing.T) {
	token := func() string {
		g := newRig(t, nil, "")
		q := g.authorize("response_type=code&client_id=c&scope=openid+email&nonce=n&redirect_uri=http://app.test/cb")
		_, tok := g.tokenJSON("grant_type=authorization_code&client_id=c&redirect_uri=http://app.test/cb&code="+q.Get("code"), nil)
		g.finish()
		return tok["id_token"].(string)
	}
	a, b := token(), token()
	if a != b {
		t.Fatal("two forks issued different ID tokens for the same sign-in")
	}
	if c, _ := verify(a); c["iss"] != StableIssuer {
		t.Fatalf("iss: %v", c["iss"])
	}
}

func TestSigningIsRepeatable(t *testing.T) {
	c := map[string]any{"sub": "x", "iat": 1}
	if sign(c) != sign(c) {
		t.Fatal("the same claims must give the same token")
	}
}

func TestConfigCheck(t *testing.T) {
	for _, c := range []Config{
		{Users: []User{{Sub: "a"}, {Sub: "a"}}},
		{Users: []User{{Email: "a@x"}, {Email: "A@x"}}},
		{Users: []User{{Claims: map[string]any{"iss": "x"}}}},
		{Users: []User{{Claims: map[string]any{"email": "x"}}}},
		{Clients: []Client{{}}},
	} {
		if err := c.Check(nil); err == nil || !strings.HasPrefix(err.Error(), "fakes.oidc.") {
			t.Errorf("%+v: %v", c, err)
		}
	}
}
