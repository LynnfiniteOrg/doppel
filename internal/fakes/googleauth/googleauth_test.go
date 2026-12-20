package googleauth

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var clock = time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)

func open(t *testing.T, dir string) *Auth {
	t.Helper()
	a, err := Open(dir, func() time.Time { return clock })
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (a *Auth) do(t *testing.T, method, target, contentType, body string, header map[string]string) Reply {
	t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	for k, v := range header {
		r.Header.Set(k, v)
	}
	rep, ok := a.Serve(r, []byte(body))
	if !ok {
		t.Fatalf("%s %s: not a sign-in path", method, target)
	}
	return rep
}

func decode(t *testing.T, rep Reply) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rep.Body, &out); err != nil {
		t.Fatalf("%d %s", rep.Status, rep.Body)
	}
	return out
}

const form = "application/x-www-form-urlencoded"

func TestOpenSharesAndSaves(t *testing.T) {
	dir := t.TempDir()
	a, b := open(t, dir), open(t, dir)
	if a != b {
		t.Fatal("two fakes of a run must share one Auth")
	}
	a.Close()
	b.Close()
	if _, err := os.Stat(filepath.Join(dir, StateName)); !os.IsNotExist(err) {
		t.Fatalf("an empty state was written: %v", err)
	}
	c := open(t, dir)
	if c == a {
		t.Fatal("a closed Auth was reused")
	}
	c.EnableUserSignIn(nil)
	if rep := c.do(t, "POST", ControlPath, "application/json", `{"user":"bob@example.com"}`, nil); rep.Status != 200 {
		t.Fatalf("%d %s", rep.Status, rep.Body)
	}
	c.Close()
	d := open(t, dir)
	defer d.Close()
	if d.data.Next == nil || d.data.Next.User != "bob@example.com" {
		t.Fatalf("the saved state: %+v", d.data)
	}
}

func TestServiceAccountsOnly(t *testing.T) {
	a := open(t, t.TempDir())
	defer a.Close()
	a.AddServiceAccount("demo-project", "http://doppel-fake-fcm/token")
	out := decode(t, a.do(t, "POST", "/token", form, "grant_type=refresh_token&refresh_token=x&client_id=c", nil))
	if out["error"] != "unsupported_grant_type" || !strings.Contains(out["error_description"].(string), "not grant_type refresh_token") {
		t.Fatalf("%v", out)
	}
	rep := a.do(t, "POST", "/token", form, "grant_type=authorization_code&code=x", nil)
	if s, _ := json.Marshal(rep.Request); string(s) != `{"grant_type":"authorization_code"}` {
		t.Fatalf("recorded %s", s)
	}
	for _, p := range []string{"/o/oauth2/v2/auth?client_id=x", "/tokeninfo", "/oauth2/v3/certs", ControlPath} {
		if _, ok := a.Serve(httptest.NewRequest("GET", p, nil), nil); ok {
			t.Errorf("%s served without user sign-in", p)
		}
	}
	if !strings.HasPrefix(serviceAccountToken("demo-project", "s"), "ya29.doppel.") {
		t.Fatal("service account tokens keep FCM's form")
	}
	id, err := a.Check(serviceAccountToken("demo-project", "https://www.googleapis.com/auth/calendar"))
	if err != nil || id.User || id.Project != "demo-project" || id.Email != ClientEmail("demo-project") || id.Scopes[0] != "https://www.googleapis.com/auth/calendar" {
		t.Fatalf("%+v %v", id, err)
	}
	if _, err := a.Check("ya29.doppel.forged.x"); err != ErrNotIssued {
		t.Fatalf("a forged token: %v", err)
	}
}

func signIn(t *testing.T, a *Auth, params url.Values) url.Values {
	t.Helper()
	rep := a.do(t, "GET", "/o/oauth2/v2/auth?"+params.Encode(), "", "", nil)
	if rep.Status != 302 {
		t.Fatalf("authorize: %d %s", rep.Status, rep.Body)
	}
	u, err := url.Parse(rep.Header.Get("Location"))
	if err != nil || !strings.HasPrefix(u.String(), "https://app.example.com/oauth/callback?") {
		t.Fatalf("redirect %s", rep.Header.Get("Location"))
	}
	return u.Query()
}

func authParams(extra ...string) url.Values {
	p := url.Values{"client_id": {"web-client"}, "redirect_uri": {"https://app.example.com/oauth/callback"}, "response_type": {"code"},
		"scope": {"openid email profile https://www.googleapis.com/auth/calendar"}, "state": {"s1"}, "access_type": {"offline"}}
	for i := 0; i+1 < len(extra); i += 2 {
		p.Set(extra[i], extra[i+1])
	}
	return p
}

func exchange(t *testing.T, a *Auth, body string) map[string]any {
	t.Helper()
	return decode(t, a.do(t, "POST", "/token", form, body, map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte("web-client:secret"))}))
}

func TestUserSignIn(t *testing.T) {
	a := open(t, t.TempDir())
	defer a.Close()
	a.EnableUserSignIn([]User{{Email: "ada@example.com", Name: "Ada Lovelace"}, {Email: "bob@example.com", Name: "Bob"}})
	verifier := "a-code-verifier-of-enough-length-0123456789"
	sum := sha256.Sum256([]byte(verifier))
	q := signIn(t, a, authParams("code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]), "code_challenge_method", "S256", "nonce", "n-1"))
	if q.Get("state") != "s1" || q.Get("scope") != "openid email profile https://www.googleapis.com/auth/calendar" || q.Get("code") != "4/0doppel0000000000000001" {
		t.Fatalf("redirect %v", q)
	}
	code := q.Get("code")
	if out := exchange(t, a, "grant_type=authorization_code&code="+url.QueryEscape(code)+"&redirect_uri=https://app.example.com/oauth/callback&code_verifier=wrong"); out["error"] != "invalid_grant" {
		t.Fatalf("a wrong verifier: %v", out)
	}
	if out := exchange(t, a, "grant_type=authorization_code&code="+url.QueryEscape(code)+"&redirect_uri=https://app.example.com/other&code_verifier="+verifier); out["error"] != "redirect_uri_mismatch" {
		t.Fatalf("another redirect_uri: %v", out)
	}
	tokens := exchange(t, a, "grant_type=authorization_code&code="+url.QueryEscape(code)+"&redirect_uri=https://app.example.com/oauth/callback&code_verifier="+verifier)
	access, refresh := tokens["access_token"].(string), tokens["refresh_token"].(string)
	if !strings.HasPrefix(access, "ya29.a0doppel") || !strings.HasPrefix(refresh, "1//0doppel") || tokens["expires_in"] != float64(3599) || tokens["token_type"] != "Bearer" {
		t.Fatalf("tokens %v", tokens)
	}
	claims := checkIDToken(t, a, tokens["id_token"].(string))
	if claims["email"] != "ada@example.com" || claims["aud"] != "web-client" || claims["nonce"] != "n-1" || claims["iss"] != "https://accounts.google.com" ||
		claims["name"] != "Ada Lovelace" || claims["iat"] != float64(clock.Unix()) {
		t.Fatalf("ID token %v", claims)
	}
	id, err := a.Check(access)
	if err != nil || !id.User || id.Email != "ada@example.com" || id.Client != "web-client" || len(id.Scopes) != 4 {
		t.Fatalf("%+v %v", id, err)
	}
	refreshed := exchange(t, a, "grant_type=refresh_token&refresh_token="+url.QueryEscape(refresh)+"&scope=https://www.googleapis.com/auth/calendar")
	if refreshed["access_token"] == nil || refreshed["access_token"] == access || refreshed["scope"] != "https://www.googleapis.com/auth/calendar" || refreshed["refresh_token"] != nil {
		t.Fatalf("refresh %v", refreshed)
	}
	if out := exchange(t, a, "grant_type=refresh_token&refresh_token="+url.QueryEscape(refresh)+"&scope=https://mail.google.com/"); out["error"] != "invalid_scope" {
		t.Fatalf("a wider scope: %v", out)
	}
	info := decode(t, a.do(t, "POST", "/tokeninfo", form, "", map[string]string{"Authorization": "Bearer " + access}))
	if info["email"] != "ada@example.com" || info["aud"] != "web-client" || info["expires_in"] != "3599" || info["access_type"] != "offline" ||
		info["exp"] != "1767607199" {
		t.Fatalf("tokeninfo %v", info)
	}
	me := decode(t, a.do(t, "GET", "/v1/userinfo", "", "", map[string]string{"Authorization": "Bearer " + access}))
	if me["email"] != "ada@example.com" || me["name"] != "Ada Lovelace" || me["email_verified"] != true || me["sub"] != id.Sub {
		t.Fatalf("userinfo %v", me)
	}
	if v2 := decode(t, a.do(t, "GET", "/oauth2/v2/userinfo", "", "", map[string]string{"Authorization": "Bearer " + access})); v2["id"] != id.Sub || v2["verified_email"] != true {
		t.Fatalf("userinfo v2 %v", v2)
	}
	if out := exchange(t, a, "grant_type=authorization_code&code="+url.QueryEscape(code)+"&redirect_uri=https://app.example.com/oauth/callback&code_verifier="+verifier); out["error"] != "invalid_grant" {
		t.Fatalf("a code used twice: %v", out)
	}
	if _, err := a.Check(access); err != ErrRevoked {
		t.Fatalf("after reuse: %v", err)
	}
	if out := exchange(t, a, "grant_type=refresh_token&refresh_token="+url.QueryEscape(refresh)); out["error"] != "invalid_grant" {
		t.Fatalf("a revoked refresh token: %v", out)
	}
	rep := a.do(t, "POST", "/token", form, "grant_type=refresh_token&refresh_token=x&client_id=web-client&client_secret=s", nil)
	if s, _ := json.Marshal(rep.Request); strings.Contains(string(s), `"x"`) || strings.Contains(string(s), `"s"`) {
		t.Fatalf("recorded %s", s)
	}
}

func TestOnlineAndRevoke(t *testing.T) {
	a := open(t, t.TempDir())
	defer a.Close()
	a.EnableUserSignIn(nil)
	p := authParams("scope", "https://www.googleapis.com/auth/calendar")
	p.Del("access_type")
	q := signIn(t, a, p)
	tokens := exchange(t, a, "grant_type=authorization_code&code="+url.QueryEscape(q.Get("code"))+"&redirect_uri=https://app.example.com/oauth/callback")
	if tokens["refresh_token"] != nil || tokens["id_token"] != nil {
		t.Fatalf("online tokens %v", tokens)
	}
	access := tokens["access_token"].(string)
	if id, _ := a.Check(access); id.Email != DefaultUser.Email {
		t.Fatalf("with no users named: %+v", id)
	}
	if rep := a.do(t, "POST", "/revoke?token="+url.QueryEscape(access), "", "", nil); rep.Status != 200 {
		t.Fatalf("revoke %d %s", rep.Status, rep.Body)
	}
	if _, err := a.Check(access); err != ErrRevoked {
		t.Fatalf("after revoke: %v", err)
	}
	if rep := a.do(t, "POST", "/revoke?token=nope", "", "", nil); rep.Status != 400 {
		t.Fatalf("an unknown token: %d", rep.Status)
	}
	if out := decode(t, a.do(t, "GET", "/tokeninfo?access_token="+url.QueryEscape(access), "", "", nil)); out["error"] != "invalid_token" {
		t.Fatalf("tokeninfo of a revoked token: %v", out)
	}
}

func TestWhoSignsIn(t *testing.T) {
	a := open(t, t.TempDir())
	defer a.Close()
	a.EnableUserSignIn([]User{{Email: "ada@example.com"}, {Email: "bob@example.com", Sub: "200"}})
	user := func(q url.Values) string {
		tokens := exchange(t, a, "grant_type=authorization_code&code="+url.QueryEscape(q.Get("code"))+"&redirect_uri=https://app.example.com/oauth/callback")
		id, err := a.Check(tokens["access_token"].(string))
		if err != nil {
			t.Fatal(err)
		}
		return id.Email + " " + id.Sub
	}
	if got := user(signIn(t, a, authParams())); !strings.HasPrefix(got, "ada@example.com 1") || len(got) != len("ada@example.com ")+21 {
		t.Fatalf("default: %s", got)
	}
	if got := user(signIn(t, a, authParams("login_hint", "bob@example.com"))); got != "bob@example.com 200" {
		t.Fatalf("login_hint: %s", got)
	}
	a.do(t, "POST", ControlPath, "application/json", `{"user":"carol@example.com"}`, nil)
	if got := user(signIn(t, a, authParams())); !strings.HasPrefix(got, "carol@example.com ") {
		t.Fatalf("the scenario's choice: %s", got)
	}
	if got := user(signIn(t, a, authParams())); !strings.HasPrefix(got, "ada@example.com ") {
		t.Fatalf("the choice applies once: %s", got)
	}
	a.do(t, "POST", ControlPath, "application/json", `{"error":"access_denied"}`, nil)
	if q := signIn(t, a, authParams()); q.Get("error") != "access_denied" || q.Get("state") != "s1" || q.Get("code") != "" {
		t.Fatalf("a refused sign-in: %v", q)
	}
	for _, body := range []string{`{}`, `{"error":"nope"}`, `{"user":"a","error":"access_denied"}`, `{"who":"a"}`} {
		if rep := a.do(t, "POST", ControlPath, "application/json", body, nil); rep.Status != 400 {
			t.Errorf("%s: %d", body, rep.Status)
		}
	}
}

func TestAuthorizeErrors(t *testing.T) {
	a := open(t, t.TempDir())
	defer a.Close()
	a.EnableUserSignIn(nil)
	for name, tc := range map[string]struct {
		params url.Values
		code   string
		stray  bool
	}{
		"no client":     {url.Values{"redirect_uri": {"https://a.test/cb"}, "response_type": {"code"}, "scope": {"email"}}, "invalid_request", true},
		"no redirect":   {url.Values{"client_id": {"c"}, "response_type": {"code"}, "scope": {"email"}}, "invalid_request", false},
		"implicit":      {url.Values{"client_id": {"c"}, "redirect_uri": {"https://a.test/cb"}, "response_type": {"token"}, "scope": {"email"}}, "unsupported_response_type", false},
		"no scope":      {url.Values{"client_id": {"c"}, "redirect_uri": {"https://a.test/cb"}, "response_type": {"code"}}, "invalid_request", false},
		"bad challenge": {url.Values{"client_id": {"c"}, "redirect_uri": {"https://a.test/cb"}, "response_type": {"code"}, "scope": {"email"}, "code_challenge": {"x"}, "code_challenge_method": {"S512"}}, "invalid_request", false},
	} {
		rep := a.do(t, "GET", "/o/oauth2/auth?"+tc.params.Encode(), "", "", nil)
		if rep.Status != 400 || !strings.Contains(string(rep.Body), "Error 400: "+tc.code) || rep.Stray != tc.stray || !strings.HasPrefix(rep.ContentType, "text/html") {
			t.Errorf("%s: %d %s stray %v", name, rep.Status, rep.Body, rep.Stray)
		}
	}
}

func checkIDToken(t *testing.T, a *Auth, tok string) map[string]any {
	t.Helper()
	parts := strings.Split(tok, ".")
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	jwks := decode(t, a.do(t, "GET", "/oauth2/v3/certs", "", "", nil))
	k := jwks["keys"].([]any)[0].(map[string]any)
	n, _ := base64.RawURLEncoding.DecodeString(k["n"].(string))
	pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: 65537}
	if k["kid"] != SigningKeyID || rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig) != nil {
		t.Fatalf("the ID token doesn't verify with v3/certs: %v", k)
	}
	pems := decode(t, a.do(t, "GET", "/oauth2/v1/certs", "", "", nil))
	block, _ := pem.Decode([]byte(pems[SigningKeyID].(string)))
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil || rsa.VerifyPKCS1v15(cert.PublicKey.(*rsa.PublicKey), crypto.SHA256, sum[:], sig) != nil {
		t.Fatalf("the ID token doesn't verify with v1/certs: %v", err)
	}
	info := decode(t, a.do(t, "GET", "/tokeninfo?id_token="+tok, "", "", nil))
	if info["aud"] != "web-client" {
		t.Fatalf("tokeninfo of an ID token %v", info)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims map[string]any
	json.Unmarshal(raw, &claims)
	return claims
}

func TestCertificateIsStable(t *testing.T) {
	if cert := certificatePEM(); cert != certificatePEM() || !strings.HasPrefix(cert, "-----BEGIN CERTIFICATE-----") {
		t.Fatal(cert)
	}
}

func TestTokensExpire(t *testing.T) {
	at := clock
	a, err := Open(t.TempDir(), func() time.Time { return at })
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	a.AddServiceAccount("demo-project", "")
	a.EnableUserSignIn(nil)
	q := signIn(t, a, authParams())
	tokens := exchange(t, a, "grant_type=authorization_code&code="+url.QueryEscape(q.Get("code"))+"&redirect_uri=https://app.example.com/oauth/callback")
	access := tokens["access_token"].(string)
	sa := serviceAccountToken("demo-project", "s")
	a.saIssued[sa] = at.Unix()
	at = clock.Add(3598 * time.Second)
	for _, tok := range []string{access, sa} {
		if id, err := a.Check(tok); err != nil || !id.Expires.Equal(clock.Add(3599*time.Second)) {
			t.Fatalf("a second before: %+v %v", id, err)
		}
	}
	at = clock.Add(3599 * time.Second)
	for _, tok := range []string{access, sa} {
		if _, err := a.Check(tok); err != ErrExpired {
			t.Fatalf("at the hour: %v", err)
		}
	}
	fresh := exchange(t, a, "grant_type=refresh_token&refresh_token="+url.QueryEscape(tokens["refresh_token"].(string)))
	if id, err := a.Check(fresh["access_token"].(string)); err != nil || !id.Expires.Equal(at.Add(3599*time.Second)) {
		t.Fatalf("refreshed: %+v %v", id, err)
	}
	a.saIssued[sa] = at.Unix()
	if _, err := a.Check(sa); err != nil {
		t.Fatalf("a service account token issued again: %v", err)
	}
}
