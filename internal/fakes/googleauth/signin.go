package googleauth

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"html"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	TokenPaths     = []string{"/token", "/o/oauth2/token", "/oauth2/v4/token"}
	AuthorizePaths = []string{"/o/oauth2/v2/auth", "/o/oauth2/auth"}
	revokePaths    = []string{"/revoke", "/o/oauth2/revoke"}
	tokeninfoPaths = []string{"/tokeninfo", "/oauth2/v3/tokeninfo", "/oauth2/v1/tokeninfo"}
	userinfoPaths  = []string{"/v1/userinfo", "/oauth2/v3/userinfo", "/oauth2/v2/userinfo", "/userinfo/v2/me"}
	certsPaths     = []string{"/oauth2/v1/certs", "/oauth2/v3/certs"}
)

const ControlPath = "/_doppel/google/next-sign-in"

func Direct(r *http.Request) bool {
	return slices.Contains(AuthorizePaths, r.URL.Path) || r.URL.Path == ControlPath
}

func (a *Auth) Serve(r *http.Request, raw []byte) (rep Reply, ok bool) {
	path := r.URL.Path
	if slices.Contains(TokenPaths, path) {
		if r.Method != http.MethodPost {
			return a.methodNotAllowed(r, "POST"), true
		}
		return a.Token(r, raw), true
	}
	if !a.UserSignIn() {
		return Reply{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case slices.Contains(AuthorizePaths, path):
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			return a.methodNotAllowed(r, "GET, POST"), true
		}
		return a.authorize(params(r, raw)), true
	case path == ControlPath:
		if r.Method != http.MethodPost {
			return a.methodNotAllowed(r, "POST"), true
		}
		return a.control(raw), true
	case slices.Contains(revokePaths, path):
		return a.revokeRequest(params(r, raw)), true
	case slices.Contains(tokeninfoPaths, path):
		return a.tokeninfo(r, params(r, raw)), true
	case slices.Contains(userinfoPaths, path):
		return a.userinfo(r, path), true
	case slices.Contains(certsPaths, path):
		if r.Method != http.MethodGet {
			return a.methodNotAllowed(r, "GET"), true
		}
		return a.certs(path), true
	}
	return Reply{}, false
}

func (a *Auth) methodNotAllowed(r *http.Request, allow string) Reply {
	rep := oauthError("invalid_request", fmt.Sprintf("doppel's fake Google sign-in does not answer %s %s", r.Method, r.URL.Path))
	rep.Status = 405
	rep.Header = http.Header{"Allow": {allow}}
	return rep
}

func params(r *http.Request, raw []byte) url.Values {
	q := r.URL.Query()
	if r.Method == http.MethodPost && strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		if form, err := url.ParseQuery(string(raw)); err == nil {
			for k, v := range form {
				q[k] = append(q[k], v...)
			}
		}
	}
	return q
}

func errorPage(code, description string) Reply {
	page := "<!doctype html><title>Error 400: " + html.EscapeString(code) + "</title><h1>Access blocked: authorization error</h1><p>Error 400: " +
		html.EscapeString(code) + "</p><p>" + html.EscapeString(description) + "</p>\n"
	return Reply{Status: 400, Body: []byte(page), ContentType: "text/html; charset=utf-8", Response: map[string]any{"error": code, "error_description": description}}
}

var signInErrors = []string{"access_denied", "admin_policy_enforced", "consent_required", "interaction_required", "login_required",
	"account_selection_required", "server_error", "temporarily_unavailable"}

func (a *Auth) authorize(p url.Values) Reply {
	rec := map[string]any{}
	for _, k := range []string{"client_id", "redirect_uri", "response_type", "scope", "state", "access_type", "prompt", "login_hint", "include_granted_scopes", "code_challenge_method"} {
		if v := p.Get(k); v != "" {
			rec[k] = v
		}
	}
	withRec := func(rep Reply) Reply { rep.Request = rec; return rep }
	client, redirect := p.Get("client_id"), p.Get("redirect_uri")
	switch {
	case client == "":
		rep := errorPage("invalid_request", "Missing required parameter: client_id")
		rep.Stray = true
		return withRec(rep)
	case redirect == "":
		return withRec(errorPage("invalid_request", "Missing required parameter: redirect_uri"))
	case !validRedirect(redirect):
		return withRec(errorPage("invalid_request", "Invalid parameter value for redirect_uri: "+redirect))
	case p.Get("response_type") != "code":
		return withRec(errorPage("unsupported_response_type", "doppel's fake Google sign-in supports response_type=code, not "+strconv.Quote(p.Get("response_type"))))
	case strings.TrimSpace(p.Get("scope")) == "":
		return withRec(errorPage("invalid_request", "Missing required parameter: scope"))
	}
	method := p.Get("code_challenge_method")
	if p.Get("code_challenge") != "" && method == "" {
		method = "plain"
	}
	if method != "" && method != "S256" && method != "plain" {
		return withRec(errorPage("invalid_request", "Invalid code_challenge_method: "+method))
	}
	back := url.Values{}
	if s := p.Get("state"); s != "" {
		back.Set("state", s)
	}
	user, failure := a.who(p.Get("login_hint"))
	if failure != "" {
		back.Set("error", failure)
		return withRec(redirectTo(redirect, back))
	}
	scope := strings.Join(strings.Fields(p.Get("scope")), " ")
	code := fmt.Sprintf("4/0doppel%016d", a.next())
	a.data.Codes[code] = &grant{Client: client, Email: user.Email, Sub: user.Sub, Name: user.Name, Scope: scope, RedirectURI: redirect,
		Challenge: p.Get("code_challenge"), Method: method, Nonce: p.Get("nonce"), Offline: p.Get("access_type") == "offline"}
	back.Set("code", code)
	back.Set("scope", scope)
	back.Set("authuser", "0")
	back.Set("prompt", "consent")
	rep := redirectTo(redirect, back)
	rep.Response = map[string]any{"location": strings.Replace(rep.Header.Get("Location"), code, "[redacted]", 1), "user": user.Email}
	return withRec(rep)
}

func validRedirect(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.Fragment == ""
}

func redirectTo(target string, add url.Values) Reply {
	u, _ := url.Parse(target)
	q := u.Query()
	for k, v := range add {
		q[k] = v
	}
	u.RawQuery = q.Encode()
	return Reply{Status: 302, Header: http.Header{"Location": {u.String()}}}
}

func (a *Auth) who(hint string) (User, string) {
	next := a.data.Next
	a.data.Next = nil
	if next != nil && next.Error != "" {
		return User{}, next.Error
	}
	email := hint
	if email == "" && next != nil {
		email = next.User
	}
	if email == "" {
		if len(a.users) > 0 {
			return a.complete(a.users[0]), ""
		}
		return a.complete(DefaultUser), ""
	}
	for _, u := range a.users {
		if strings.EqualFold(u.Email, email) {
			return a.complete(u), ""
		}
	}
	return a.complete(User{Email: email}), ""
}

func (a *Auth) complete(u User) User {
	if u.Sub == "" {
		sum := sha256.Sum256([]byte(strings.ToLower(u.Email)))
		u.Sub = fmt.Sprintf("1%020d", binary.BigEndian.Uint64(sum[:8]))
	}
	return u
}

func (a *Auth) control(raw []byte) Reply {
	var req next
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || (req.User == "") == (req.Error == "") {
		return jsonReply(400, map[string]string{"error": `send {"user": "<email>"} or {"error": "access_denied"}`})
	}
	if req.Error != "" && !slices.Contains(signInErrors, req.Error) {
		return jsonReply(400, map[string]string{"error": "the next sign-in can fail with one of " + strings.Join(signInErrors, ", ")})
	}
	a.data.Next = &req
	return jsonReply(200, map[string]any{"next": req})
}

func (a *Auth) revokeRequest(p url.Values) Reply {
	tok := p.Get("token")
	if tok == "" {
		rep := oauthError("invalid_request", "Missing required parameter: token")
		rep.Stray = true
		return rep
	}
	if strings.HasPrefix(tok, serviceAccountPrefix) {
		rep := oauthError("unsupported_token_type", "doppel's fake Google sign-in can't revoke a service account's access token")
		rep.Request = map[string]any{"token": "[redacted]"}
		return rep
	}
	var rep Reply
	if a.revoke(tok) {
		rep = jsonReply(200, map[string]any{})
	} else {
		rep = oauthError("invalid_token", "Token expired or revoked")
	}
	rep.Request = map[string]any{"token": "[redacted]"}
	return rep
}

func bearerOr(r *http.Request, p url.Values, name string) string {
	if t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return strings.TrimSpace(t)
	}
	return p.Get(name)
}

func (a *Auth) tokeninfo(r *http.Request, p url.Values) Reply {
	invalid := oauthError("invalid_token", "Invalid Value")
	if id := p.Get("id_token"); id != "" {
		claims, ok := verifyJWT(id)
		if !ok {
			return invalid
		}
		out := map[string]any{}
		for k, v := range claims {
			out[k] = fmt.Sprint(v)
		}
		out["alg"], out["kid"], out["typ"] = "RS256", SigningKeyID, "JWT"
		rep := jsonReply(200, out)
		rep.Request = map[string]any{"id_token": "[redacted]"}
		return rep
	}
	tok := bearerOr(r, p, "access_token")
	if tok == "" {
		rep := oauthError("invalid_request", "Missing required parameter: access_token")
		rep.Stray = true
		return rep
	}
	a.mu.Unlock()
	id, err := a.Check(tok)
	a.mu.Lock()
	if err != nil {
		invalid.Request = map[string]any{"access_token": "[redacted]"}
		return invalid
	}
	exp := strconv.FormatInt(id.Expires.Unix(), 10)
	left := strconv.FormatInt(id.Expires.Unix()-a.clock().Unix(), 10)
	out := map[string]any{"scope": strings.Join(id.Scopes, " "), "exp": exp, "expires_in": left, "access_type": "online"}
	if id.User {
		out["azp"], out["aud"], out["sub"], out["email"], out["email_verified"] = id.Client, id.Client, id.Sub, id.Email, "true"
		if g := a.data.Access[tok]; g != nil && g.Offline {
			out["access_type"] = "offline"
		}
	} else {
		out["azp"], out["aud"], out["email"], out["email_verified"] = id.Email, id.Email, id.Email, "true"
	}
	rep := jsonReply(200, out)
	rep.Request = map[string]any{"access_token": "[redacted]"}
	return rep
}

func (a *Auth) userinfo(r *http.Request, path string) Reply {
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if tok == "" {
		tok = r.URL.Query().Get("access_token")
	}
	a.mu.Unlock()
	id, err := a.Check(strings.TrimSpace(tok))
	a.mu.Lock()
	if tok == "" || err != nil {
		rep := jsonReply(401, map[string]any{"error": map[string]any{"code": 401, "message": "Request is missing required authentication credential. Expected OAuth 2 access token, login cookie or other valid authentication credential.", "status": "UNAUTHENTICATED"}})
		rep.Header = http.Header{"Www-Authenticate": {`Bearer realm="https://accounts.google.com/", error="invalid_token"`}}
		rep.Stray = tok == ""
		return rep
	}
	email := slices.ContainsFunc(id.Scopes, func(s string) bool { return s == "email" || strings.HasSuffix(s, "/userinfo.email") })
	profile := slices.ContainsFunc(id.Scopes, func(s string) bool { return s == "profile" || strings.HasSuffix(s, "/userinfo.profile") })
	if !email && !profile && !slices.Contains(id.Scopes, "openid") {
		return jsonReply(403, map[string]any{"error": map[string]any{"code": 403, "message": "Request had insufficient authentication scopes.", "status": "PERMISSION_DENIED"}})
	}
	v2 := path == "/oauth2/v2/userinfo" || path == "/userinfo/v2/me"
	out := map[string]any{}
	if v2 {
		out["id"] = id.Sub
	} else {
		out["sub"] = id.Sub
	}
	if email {
		out["email"] = id.Email
		if v2 {
			out["verified_email"] = true
		} else {
			out["email_verified"] = true
		}
	}
	if profile && id.Name != "" {
		out["name"] = id.Name
	}
	return jsonReply(200, out)
}

func (a *Auth) certs(path string) Reply {
	if path == "/oauth2/v3/certs" {
		pub := PrivateKey.PublicKey
		return jsonReply(200, map[string]any{"keys": []any{map[string]any{"kty": "RSA", "alg": "RS256", "use": "sig", "kid": SigningKeyID,
			"n": b64.EncodeToString(pub.N.Bytes()), "e": b64.EncodeToString(big.NewInt(int64(pub.E)).Bytes())}}})
	}
	return jsonReply(200, map[string]string{SigningKeyID: certificatePEM()})
}

var certificatePEM = sync.OnceValue(func() string {
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "doppel fake Google sign-in"},
		NotBefore:    time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(zeros{}, tmpl, tmpl, &PrivateKey.PublicKey, PrivateKey)
	if err != nil {
		panic("googleauth: " + err.Error())
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
})

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func verifyJWT(tok string) (map[string]any, bool) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return nil, false
	}
	if signJWTInput(parts[0]+"."+parts[1]) != parts[2] {
		return nil, false
	}
	raw, err := b64.DecodeString(parts[1])
	var claims map[string]any
	if err != nil || json.Unmarshal(raw, &claims) != nil {
		return nil, false
	}
	return claims, true
}
