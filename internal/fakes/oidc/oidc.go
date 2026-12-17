package oidc

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const (
	discoveryPath  = "/.well-known/openid-configuration"
	asMetadataPath = "/.well-known/oauth-authorization-server"
	jwksPath       = "/jwks"
	authorizePath  = "/authorize"
	tokenPath      = "/token"
	userinfoPath   = "/userinfo"
	endSessionPath = "/end_session"
	revokePath     = "/revoke"
	introspectPath = "/introspect"
	ControlPath    = "/_doppel/next-sign-in"
)

const StableIssuer = "http://doppel-fake-oidc"

const lifetime = time.Hour

type Fake struct {
	mu    sync.Mutex
	file  string
	cfg   *Config
	data  data
	clock func() time.Time
	rec   *record.Recorder
	act   *record.Activity
	base  string
}

type data struct {
	Counters map[string]int    `json:"counters"`
	Codes    map[string]*grant `json:"codes"`
	Tokens   map[string]*grant `json:"tokens"`
	Next     *next             `json:"next,omitempty"`
}

type grant struct {
	Kind        string   `json:"kind"`
	ClientID    string   `json:"client_id"`
	Sub         string   `json:"sub,omitempty"`
	Scope       string   `json:"scope"`
	SID         string   `json:"sid,omitempty"`
	AuthTime    int64    `json:"auth_time,omitempty"`
	Nonce       string   `json:"nonce,omitempty"`
	RedirectURI string   `json:"redirect_uri,omitempty"`
	Challenge   string   `json:"code_challenge,omitempty"`
	Method      string   `json:"code_challenge_method,omitempty"`
	Issued      []string `json:"issued,omitempty"`
	Used        bool     `json:"used,omitempty"`
	Revoked     bool     `json:"revoked,omitempty"`
	Exp         int64    `json:"exp,omitempty"`
}

type next struct {
	User             string `json:"user,omitempty"`
	Error            string `json:"error,omitempty"`
	ErrorDescription string `json:"error_description,omitempty"`
}

func New(file string, cfg *Config, clock func() time.Time, rec *record.Recorder, act *record.Activity) (*Fake, error) {
	f := &Fake{file: file, cfg: cfg, clock: clock, rec: rec, act: act,
		data: data{Counters: map[string]int{}, Codes: map[string]*grant{}, Tokens: map[string]*grant{}}}
	if b, err := os.ReadFile(file); err == nil {
		if err := json.Unmarshal(b, &f.data); err != nil {
			return nil, fmt.Errorf("oidc fake state: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return f, nil
}

func (f *Fake) SetBaseURL(url string) {
	f.mu.Lock()
	f.base = strings.TrimSuffix(url, "/")
	f.mu.Unlock()
}

func (f *Fake) baseURL() string {
	if f.base == "" {
		return StableIssuer
	}
	return f.base
}

func (f *Fake) issuer() string { return f.baseURL() }

func (f *Fake) endpoint(path string) string { return f.baseURL() + path }

func (f *Fake) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, err := json.MarshalIndent(f.data, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(f.file, b, 0o644)
}

type reply struct {
	status      int
	contentType string
	body        []byte
	location    string
	header      http.Header
	stray       bool
}

func jsonReply(status int, v any) reply {
	b, _ := json.Marshal(v)
	return reply{status: status, contentType: "application/json", body: b}
}

func oauthError(status int, code, description string) reply {
	return jsonReply(status, map[string]string{"error": code, "error_description": description})
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == authorizePath || r.URL.Path == ControlPath {
		defer fake.Direct(f.act, nil)()
	}
	f.act.Begin()
	defer f.act.End()
	raw, _ := io.ReadAll(r.Body)
	call := record.Call{Service: "oidc", Kind: record.Request, Method: r.Method, Path: r.URL.Path}
	if r.URL.RawQuery != "" {
		call.Query = redact(record.Form(r.URL.Query()))
	}
	if len(raw) > 0 {
		call.Request = redact(record.Body(r.Header.Get("Content-Type"), raw))
	}
	f.mu.Lock()
	rep := f.route(r, raw)
	f.mu.Unlock()
	for k, v := range rep.header {
		w.Header()[http.CanonicalHeaderKey(k)] = v
	}
	call.Status = rep.status
	if rep.location != "" {
		w.Header().Set("Location", rep.location)
		w.WriteHeader(rep.status)
		call.Response = map[string]any{"location": rep.location}
	} else {
		w.Header().Set("Content-Type", rep.contentType)
		w.WriteHeader(rep.status)
		w.Write(rep.body)
		call.Response = record.Body(rep.contentType, rep.body)
	}
	if rep.stray {
		f.rec.AddStray(call)
	} else {
		f.rec.Add(call)
	}
}

func redact(v any) any {
	if m, ok := v.(map[string]any); ok {
		if _, ok := m["client_secret"]; ok {
			m["client_secret"] = "[redacted]"
		}
	}
	return v
}

func form(r *http.Request, raw []byte) (url.Values, bool) {
	if r.Method == http.MethodGet {
		return r.URL.Query(), true
	}
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/x-www-form-urlencoded" {
		return nil, false
	}
	v, err := url.ParseQuery(string(raw))
	return v, err == nil
}

func (f *Fake) route(r *http.Request, raw []byte) reply {
	get := r.Method == http.MethodGet
	post := r.Method == http.MethodPost
	switch r.URL.Path {
	case discoveryPath, asMetadataPath:
		if get {
			return jsonReply(200, f.discovery())
		}
	case jwksPath:
		if get {
			return jsonReply(200, jwks())
		}
	case authorizePath:
		if get || post {
			return f.authorize(r, raw)
		}
	case tokenPath:
		if post {
			return f.token(r, raw)
		}
	case userinfoPath:
		if get || post {
			return f.userinfo(r, raw)
		}
	case endSessionPath:
		if get || post {
			return f.endSession(r, raw)
		}
	case revokePath:
		if post {
			return f.revoke(r, raw)
		}
	case introspectPath:
		if post {
			return f.introspect(r, raw)
		}
	case ControlPath:
		if post {
			return f.control(raw)
		}
	default:
		rep := oauthError(404, "not_found", fmt.Sprintf("doppel's fake OIDC provider does not serve %s %s", r.Method, r.URL.Path))
		rep.stray = r.Header.Get("Authorization") == "" && r.URL.Query().Get("client_id") == ""
		return rep
	}
	return reply{status: 405, contentType: "application/json", header: http.Header{"Allow": {allowed(r.URL.Path)}},
		body: mustJSON(map[string]string{"error": "invalid_request", "error_description": fmt.Sprintf("doppel's fake OIDC provider does not answer %s %s", r.Method, r.URL.Path)})}
}

func allowed(path string) string {
	switch path {
	case authorizePath, userinfoPath, endSessionPath:
		return "GET, POST"
	case tokenPath, revokePath, introspectPath, ControlPath:
		return "POST"
	}
	return "GET"
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func (f *Fake) discovery() map[string]any {
	return map[string]any{
		"issuer":                                f.issuer(),
		"authorization_endpoint":                f.endpoint(authorizePath),
		"token_endpoint":                        f.endpoint(tokenPath),
		"userinfo_endpoint":                     f.endpoint(userinfoPath),
		"jwks_uri":                              f.endpoint(jwksPath),
		"end_session_endpoint":                  f.endpoint(endSessionPath),
		"revocation_endpoint":                   f.endpoint(revokePath),
		"introspection_endpoint":                f.endpoint(introspectPath),
		"response_types_supported":              []string{"code"},
		"response_modes_supported":              []string{"query", "form_post"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token", "client_credentials"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"scopes_supported":                      []string{"openid", "profile", "email", "phone", "address", "offline_access"},
		"claims_supported": []string{"sub", "iss", "aud", "exp", "iat", "auth_time", "nonce", "azp", "at_hash", "sid",
			"name", "email", "email_verified"},
		"token_endpoint_auth_methods_supported":         authMethods,
		"revocation_endpoint_auth_methods_supported":    authMethods,
		"introspection_endpoint_auth_methods_supported": authMethods,
		"code_challenge_methods_supported":              []string{"S256", "plain"},
		"request_parameter_supported":                   false,
		"request_uri_parameter_supported":               false,
		"claims_parameter_supported":                    false,
	}
}

var authMethods = []string{"client_secret_basic", "client_secret_post", "none"}

func (f *Fake) newID(kind string) string {
	f.data.Counters[kind]++
	return fmt.Sprintf("%s_doppel%014d", kind, f.data.Counters[kind])
}

func (f *Fake) client(id string) (*Client, bool) {
	for i := range f.cfg.Clients {
		if f.cfg.Clients[i].ClientID == id {
			return &f.cfg.Clients[i], true
		}
	}
	return nil, len(f.cfg.Clients) == 0
}

func matches(registered []string, uri string) bool {
	if len(registered) == 0 {
		return true
	}
	u, err := url.Parse(uri)
	if err != nil || !u.IsAbs() {
		return false
	}
	for _, reg := range registered {
		if reg == uri || (strings.HasPrefix(reg, "/") && strings.HasSuffix(u.Path, reg)) {
			return true
		}
	}
	return false
}

func (f *Fake) findUser(hint string) *User {
	for i := range f.cfg.Users {
		u := &f.cfg.Users[i]
		if u.Sub == hint || (u.Email != "" && strings.EqualFold(u.Email, hint)) {
			return u
		}
	}
	return nil
}

func hasScope(scope, want string) bool { return slices.Contains(strings.Fields(scope), want) }

var claimScope = map[string]string{
	"family_name": "profile", "given_name": "profile", "middle_name": "profile", "nickname": "profile",
	"preferred_username": "profile", "profile": "profile", "picture": "profile", "website": "profile",
	"gender": "profile", "birthdate": "profile", "zoneinfo": "profile", "locale": "profile", "updated_at": "profile",
	"email_verified": "email", "phone_number": "phone", "phone_number_verified": "phone", "address": "address",
}

func (u *User) claims(scope string) map[string]any {
	out := map[string]any{"sub": u.Sub}
	if hasScope(scope, "profile") && u.Name != "" {
		out["name"] = u.Name
	}
	if hasScope(scope, "email") && u.Email != "" {
		out["email"] = u.Email
		out["email_verified"] = true
	}
	for k, v := range u.Claims {
		if s := claimScope[k]; s == "" || hasScope(scope, s) {
			out[k] = v
		}
	}
	return out
}

func (f *Fake) authorize(r *http.Request, raw []byte) reply {
	q, ok := form(r, raw)
	if !ok {
		return oauthError(400, "invalid_request", "an authorization request by POST must be form-encoded")
	}
	clientID, redirect := q.Get("client_id"), q.Get("redirect_uri")
	cl, ok := f.client(clientID)
	if clientID == "" || !ok {
		return oauthError(400, "invalid_client", fmt.Sprintf("unknown client_id %q", clientID))
	}
	if redirect == "" {
		return oauthError(400, "invalid_request", "redirect_uri is required")
	}
	if cl != nil && !matches(cl.RedirectURIs, redirect) {
		return oauthError(400, "invalid_request", fmt.Sprintf("redirect_uri %q is not registered for client %q", redirect, clientID))
	}
	if u, err := url.Parse(redirect); err != nil || !u.IsAbs() {
		return oauthError(400, "invalid_request", "redirect_uri must be an absolute URL")
	}
	mode := q.Get("response_mode")
	if mode == "" {
		mode = "query"
	}
	back := func(params url.Values) reply {
		if s := q.Get("state"); s != "" {
			params.Set("state", s)
		}
		if mode == "form_post" {
			return formPost(redirect, params)
		}
		return reply{status: http.StatusFound, location: withQuery(redirect, params)}
	}
	fail := func(code, description string) reply {
		return back(url.Values{"error": {code}, "error_description": {description}})
	}
	if mode != "query" && mode != "form_post" {
		mode = "query"
		return fail("invalid_request", fmt.Sprintf("doppel's fake OIDC provider does not support response_mode=%s (query, form_post)", q.Get("response_mode")))
	}
	switch {
	case q.Get("response_type") != "code":
		return fail("unsupported_response_type", fmt.Sprintf("doppel's fake OIDC provider supports response_type=code only (got %q)", q.Get("response_type")))
	case q.Has("request"):
		return fail("request_not_supported", "request objects are not supported")
	case q.Has("request_uri"):
		return fail("request_uri_not_supported", "request_uri is not supported")
	case q.Has("claims"):
		return fail("invalid_request", "doppel's fake OIDC provider does not support the claims parameter")
	}
	challenge, method := q.Get("code_challenge"), q.Get("code_challenge_method")
	if challenge == "" && method != "" {
		return fail("invalid_request", "code_challenge_method without code_challenge")
	}
	if challenge != "" {
		if method == "" {
			method = "plain"
		}
		if method != "S256" && method != "plain" {
			return fail("invalid_request", fmt.Sprintf("code_challenge_method %q is not supported (S256, plain)", method))
		}
	}
	n := f.data.Next
	f.data.Next = nil
	if n != nil && n.Error != "" {
		desc := n.ErrorDescription
		if desc == "" {
			desc = "The sign-in was refused (doppel's fake OIDC provider, " + ControlPath + ")."
		}
		return fail(n.Error, desc)
	}
	u := &f.cfg.Users[0]
	if hint := q.Get("login_hint"); hint != "" {
		if u = f.findUser(hint); u == nil {
			return fail("invalid_request", fmt.Sprintf("no user in fakes.oidc.users has sub or email %q (login_hint)", hint))
		}
	} else if n != nil && n.User != "" {
		u = f.findUser(n.User)
	}
	code := f.newID("code")
	f.data.Codes[code] = &grant{Kind: "code", ClientID: clientID, Sub: u.Sub, Scope: q.Get("scope"), SID: f.newID("sid"),
		AuthTime: f.clock().Unix(), Nonce: q.Get("nonce"), RedirectURI: redirect, Challenge: challenge, Method: method}
	return back(url.Values{"code": {code}})
}

func withQuery(uri string, params url.Values) string {
	u, err := url.Parse(uri)
	if err != nil {
		return uri
	}
	q := u.Query()
	for k, v := range params {
		q[k] = v
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func formPost(action string, params url.Values) reply {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><html><head><title>Submit This Form</title></head><body onload="document.forms[0].submit()"><form method="post" action="`)
	b.WriteString(html.EscapeString(action))
	b.WriteString(`">`)
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, `<input type="hidden" name="%s" value="%s"/>`, html.EscapeString(k), html.EscapeString(params.Get(k)))
	}
	b.WriteString(`</form></body></html>`)
	return reply{status: 200, contentType: "text/html; charset=utf-8", body: []byte(b.String()),
		header: http.Header{"Cache-Control": {"no-store"}}}
}

func (f *Fake) authenticate(r *http.Request, p url.Values) (string, *reply) {
	id, secret, basic := r.BasicAuth()
	if basic {
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
		if p.Has("client_secret") {
			rep := oauthError(400, "invalid_request", "the client authenticated with more than one method (basic and client_secret)")
			return "", &rep
		}
	} else {
		id, secret = p.Get("client_id"), p.Get("client_secret")
	}
	invalid := func(desc string) (string, *reply) {
		rep := oauthError(401, "invalid_client", desc)
		if basic {
			rep.header = http.Header{"WWW-Authenticate": {`Basic realm="doppel-fake-oidc"`}}
		}
		return "", &rep
	}
	if p.Has("client_assertion") {
		return invalid("doppel's fake OIDC provider does not support client assertions (private_key_jwt, client_secret_jwt)")
	}
	if id == "" {
		_, rep := invalid("client authentication is required")
		rep.stray = true
		return "", rep
	}
	cl, ok := f.client(id)
	if !ok {
		return invalid(fmt.Sprintf("unknown client %q", id))
	}
	if cl != nil && cl.ClientSecret != "" && subtle.ConstantTimeCompare([]byte(cl.ClientSecret), []byte(secret)) != 1 {
		return invalid("client authentication failed")
	}
	return id, nil
}

func (f *Fake) token(r *http.Request, raw []byte) reply {
	p, ok := form(r, raw)
	if !ok {
		return oauthError(400, "invalid_request", "the token request must be form-encoded (application/x-www-form-urlencoded)")
	}
	clientID, rep := f.authenticate(r, p)
	if rep != nil {
		return *rep
	}
	var out reply
	switch gt := p.Get("grant_type"); gt {
	case "authorization_code":
		out = f.codeGrant(clientID, p)
	case "refresh_token":
		out = f.refreshGrant(clientID, p)
	case "client_credentials":
		out = f.clientCredentials(clientID, p)
	case "":
		out = oauthError(400, "invalid_request", "grant_type is required")
	default:
		out = oauthError(400, "unsupported_grant_type", fmt.Sprintf("doppel's fake OIDC provider does not support grant_type=%s", gt))
	}
	if out.header == nil {
		out.header = http.Header{}
	}
	out.header.Set("Cache-Control", "no-store")
	out.header.Set("Pragma", "no-cache")
	return out
}

func (f *Fake) codeGrant(clientID string, p url.Values) reply {
	c := f.data.Codes[p.Get("code")]
	if c == nil || c.ClientID != clientID {
		return oauthError(400, "invalid_grant", "the authorization code is invalid or was issued to another client")
	}
	if c.Used {
		f.revokeAll(c.Issued)
		return oauthError(400, "invalid_grant", "the authorization code was already used")
	}
	if p.Get("redirect_uri") != c.RedirectURI {
		return oauthError(400, "invalid_grant", "redirect_uri does not match the authorization request")
	}
	verifier := p.Get("code_verifier")
	switch {
	case c.Challenge == "" && verifier != "":
		return oauthError(400, "invalid_grant", "code_verifier was sent but the authorization request had no code_challenge")
	case c.Challenge != "" && verifier == "":
		return oauthError(400, "invalid_grant", "code_verifier is required")
	case c.Challenge != "" && c.Method == "S256" && halfHashFull(verifier) != c.Challenge,
		c.Challenge != "" && c.Method == "plain" && verifier != c.Challenge:
		return oauthError(400, "invalid_grant", "code_verifier does not match the code_challenge")
	}
	c.Used = true
	access := f.issue("access", c, "")
	refresh := f.issue("refresh", c, "")
	c.Issued = []string{access, refresh}
	body := map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": int(lifetime.Seconds()),
		"refresh_token": refresh, "scope": c.Scope}
	if hasScope(c.Scope, "openid") {
		body["id_token"] = f.idToken(c, access, true)
	}
	return jsonReply(200, body)
}

func halfHashFull(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return b64.EncodeToString(sum[:])
}

func (f *Fake) issue(kind string, g *grant, scope string) string {
	if scope == "" {
		scope = g.Scope
	}
	prefix := map[string]string{"access": "at", "refresh": "rt"}[kind]
	t := f.newID(prefix)
	f.data.Tokens[t] = &grant{Kind: kind, ClientID: g.ClientID, Sub: g.Sub, Scope: scope, SID: g.SID, AuthTime: g.AuthTime,
		Nonce: g.Nonce, Exp: f.clock().Add(lifetime).Unix()}
	if kind == "refresh" {
		f.data.Tokens[t].Exp = 0
	}
	return t
}

func (f *Fake) idToken(g *grant, access string, withNonce bool) string {
	claims := f.idClaims(g, access, withNonce)
	claims["iss"] = f.issuer()
	return sign(claims)
}

func (f *Fake) idClaims(g *grant, access string, withNonce bool) map[string]any {
	claims := map[string]any{}
	if u := f.findUser(g.Sub); u != nil {
		claims = u.claims(g.Scope)
	}
	claims["sub"], claims["aud"], claims["azp"] = g.Sub, g.ClientID, g.ClientID
	claims["iat"], claims["exp"], claims["auth_time"] = f.clock().Unix(), f.clock().Add(lifetime).Unix(), g.AuthTime
	claims["sid"], claims["at_hash"] = g.SID, halfHash(access)
	if withNonce && g.Nonce != "" {
		claims["nonce"] = g.Nonce
	}
	return claims
}

func (f *Fake) refreshGrant(clientID string, p url.Values) reply {
	rt := f.data.Tokens[p.Get("refresh_token")]
	if rt == nil || rt.Kind != "refresh" || rt.Revoked || rt.ClientID != clientID {
		return oauthError(400, "invalid_grant", "the refresh token is invalid, revoked or was issued to another client")
	}
	scope := rt.Scope
	if s := p.Get("scope"); s != "" {
		for _, x := range strings.Fields(s) {
			if !hasScope(rt.Scope, x) {
				return oauthError(400, "invalid_scope", fmt.Sprintf("scope %q was not granted to this refresh token", x))
			}
		}
		scope = s
	}
	g := *rt
	g.Scope = scope
	access := f.issue("access", &g, scope)
	rt.Issued = append(rt.Issued, access)
	body := map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": int(lifetime.Seconds()),
		"refresh_token": p.Get("refresh_token"), "scope": scope}
	if hasScope(scope, "openid") {
		body["id_token"] = f.idToken(&g, access, false)
	}
	return jsonReply(200, body)
}

func (f *Fake) clientCredentials(clientID string, p url.Values) reply {
	if cl, _ := f.client(clientID); cl != nil && cl.ClientSecret == "" {
		return oauthError(400, "unauthorized_client", "a public client can't use the client_credentials grant")
	}
	g := &grant{ClientID: clientID, Scope: p.Get("scope")}
	access := f.issue("access", g, "")
	return jsonReply(200, map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": int(lifetime.Seconds()), "scope": g.Scope})
}

func (f *Fake) revokeAll(tokens []string) {
	for _, t := range tokens {
		if g := f.data.Tokens[t]; g != nil {
			g.Revoked = true
			f.revokeAll(g.Issued)
		}
	}
}

func bearerError(status int, code, description string) reply {
	rep := oauthError(status, code, description)
	rep.header = http.Header{"WWW-Authenticate": {fmt.Sprintf(`Bearer error="%s", error_description="%s"`, code, description)}}
	return rep
}

func (f *Fake) userinfo(r *http.Request, raw []byte) reply {
	token := ""
	if t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		token = t
	}
	if r.Header.Get("Authorization") == "" && r.Method == http.MethodPost {
		if p, ok := form(r, raw); ok {
			token = p.Get("access_token")
		}
	}
	if token == "" {
		return reply{status: 401, contentType: "application/json", stray: true,
			header: http.Header{"WWW-Authenticate": {`Bearer realm="doppel-fake-oidc"`}},
			body:   mustJSON(map[string]string{"error": "invalid_request", "error_description": "no access token"})}
	}
	g := f.data.Tokens[token]
	switch {
	case g == nil || g.Kind != "access" || g.Revoked:
		return bearerError(401, "invalid_token", "the access token is invalid or revoked")
	case g.Sub == "":
		return bearerError(401, "invalid_token", "the access token has no user (client_credentials)")
	case !hasScope(g.Scope, "openid"):
		return bearerError(403, "insufficient_scope", "the access token lacks the openid scope")
	}
	u := f.findUser(g.Sub)
	if u == nil {
		return bearerError(401, "invalid_token", "the token's user is no longer in fakes.oidc.users")
	}
	return jsonReply(200, u.claims(g.Scope))
}

func (f *Fake) endSession(r *http.Request, raw []byte) reply {
	p, ok := form(r, raw)
	if !ok {
		return oauthError(400, "invalid_request", "a logout request by POST must be form-encoded")
	}
	clientID := p.Get("client_id")
	var sid string
	if hint := p.Get("id_token_hint"); hint != "" {
		claims, err := verify(hint)
		if err != nil {
			return oauthError(400, "invalid_request", "id_token_hint: "+err.Error())
		}
		aud, _ := claims["aud"].(string)
		if clientID != "" && aud != clientID {
			return oauthError(400, "invalid_request", "id_token_hint was issued to another client")
		}
		clientID = aud
		sid, _ = claims["sid"].(string)
	}
	if sid != "" {
		for _, g := range f.data.Tokens {
			if g.SID == sid {
				g.Revoked = true
			}
		}
	}
	redirect := p.Get("post_logout_redirect_uri")
	if redirect == "" {
		return reply{status: 200, contentType: "text/html; charset=utf-8",
			body: []byte("<!DOCTYPE html><html><head><title>Signed out</title></head><body><p>You have been signed out.</p></body></html>")}
	}
	if clientID == "" {
		return oauthError(400, "invalid_request", "post_logout_redirect_uri needs id_token_hint or client_id")
	}
	cl, known := f.client(clientID)
	if !known {
		return oauthError(400, "invalid_request", fmt.Sprintf("unknown client_id %q", clientID))
	}
	if u, err := url.Parse(redirect); err != nil || !u.IsAbs() || (cl != nil && !matches(cl.PostLogoutRedirectURIs, redirect)) {
		return oauthError(400, "invalid_request", fmt.Sprintf("post_logout_redirect_uri %q is not registered for client %q", redirect, clientID))
	}
	params := url.Values{}
	if s := p.Get("state"); s != "" {
		params.Set("state", s)
	}
	return reply{status: http.StatusFound, location: withQuery(redirect, params)}
}

func (f *Fake) revoke(r *http.Request, raw []byte) reply {
	p, ok := form(r, raw)
	if !ok {
		return oauthError(400, "invalid_request", "the revocation request must be form-encoded")
	}
	clientID, rep := f.authenticate(r, p)
	if rep != nil {
		return *rep
	}
	if !p.Has("token") {
		return oauthError(400, "invalid_request", "token is required")
	}
	g := f.data.Tokens[p.Get("token")]
	if g != nil && g.ClientID != clientID {
		return oauthError(400, "invalid_request", "the token was issued to another client")
	}
	if g != nil {
		g.Revoked = true
		f.revokeAll(g.Issued)
	}
	return reply{status: 200, contentType: "application/json", body: nil}
}

func (f *Fake) introspect(r *http.Request, raw []byte) reply {
	p, ok := form(r, raw)
	if !ok {
		return oauthError(400, "invalid_request", "the introspection request must be form-encoded")
	}
	if _, rep := f.authenticate(r, p); rep != nil {
		return *rep
	}
	if !p.Has("token") {
		return oauthError(400, "invalid_request", "token is required")
	}
	g := f.data.Tokens[p.Get("token")]
	if g == nil || g.Revoked {
		return jsonReply(200, map[string]any{"active": false})
	}
	out := map[string]any{"active": true, "client_id": g.ClientID, "scope": g.Scope, "iss": f.issuer(),
		"iat": f.clock().Unix(), "token_type": "Bearer"}
	if g.Kind == "refresh" {
		out["token_type"] = "refresh_token"
	} else {
		out["exp"] = g.Exp
	}
	if g.Sub != "" {
		out["sub"], out["aud"] = g.Sub, g.ClientID
		if u := f.findUser(g.Sub); u != nil && u.Email != "" {
			out["username"] = u.Email
		}
	}
	return jsonReply(200, out)
}

func (f *Fake) control(raw []byte) reply {
	var n next
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&n); err != nil {
		return oauthError(400, "invalid_request", `send {"user": "<sub or email>"} or {"error": "access_denied"}`)
	}
	if (n.User == "") == (n.Error == "") {
		return oauthError(400, "invalid_request", "send one of user or error")
	}
	if n.User != "" && f.findUser(n.User) == nil {
		return oauthError(400, "invalid_request", fmt.Sprintf("no user in fakes.oidc.users has sub or email %q", n.User))
	}
	if n.Error != "" && !slices.Contains(controlErrors, n.Error) {
		return oauthError(400, "invalid_request", fmt.Sprintf("error %q is not one of %s", n.Error, strings.Join(controlErrors, ", ")))
	}
	f.data.Next = &n
	return jsonReply(200, map[string]any{"next": n})
}

var controlErrors = []string{"access_denied", "login_required", "consent_required", "interaction_required",
	"account_selection_required", "temporarily_unavailable", "server_error"}
