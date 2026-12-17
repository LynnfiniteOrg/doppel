package googleauth

import (
	"crypto"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

var b64 = base64.RawURLEncoding

const (
	GrantJWTBearer = "urn:ietf:params:oauth:grant-type:jwt-bearer"
	GrantCode      = "authorization_code"
	GrantRefresh   = "refresh_token"
)

const AccessTokenLifetime = 3599

var googleAudiences = []string{"https://oauth2.googleapis.com/token", "https://accounts.google.com/o/oauth2/token", "https://www.googleapis.com/oauth2/v4/token"}

type grantError struct{ code, description string }

func (e *grantError) Error() string { return e.code + ": " + e.description }

func (a *Auth) Token(r *http.Request, raw []byte) Reply {
	a.mu.Lock()
	defer a.mu.Unlock()
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	form, err := url.ParseQuery(string(raw))
	if media != "application/x-www-form-urlencoded" || err != nil {
		return oauthError("invalid_request", "the token request must be form-encoded")
	}
	rec := map[string]any{"grant_type": form.Get("grant_type")}
	if form.Has("assertion") {
		rec["assertion"] = "[redacted]"
	}
	if a.userSignIn {
		for _, k := range []string{"code", "refresh_token", "client_secret", "code_verifier"} {
			if form.Has(k) {
				rec[k] = "[redacted]"
			}
		}
		for _, k := range []string{"client_id", "redirect_uri", "scope"} {
			if form.Has(k) {
				rec[k] = form.Get(k)
			}
		}
	}
	var rep Reply
	switch gt := form.Get("grant_type"); {
	case gt == GrantJWTBearer:
		project, scope, err := a.verifyAssertion(form.Get("assertion"))
		if err != nil {
			ge := err.(*grantError)
			rep = oauthError(ge.code, ge.description)
			break
		}
		tok := serviceAccountToken(project, scope)
		a.saIssued[tok] = a.clock().Unix()
		rep = jsonReply(200, map[string]any{"access_token": tok, "expires_in": AccessTokenLifetime, "token_type": "Bearer"})
		rep.Response = map[string]any{"access_token": "[redacted]", "expires_in": AccessTokenLifetime, "token_type": "Bearer", "scope": scope}
	case gt == "":
		rep = oauthError("invalid_request", "Missing required parameter: grant_type")
	case a.userSignIn && (gt == GrantCode || gt == GrantRefresh):
		rep = a.userGrant(r, form)
	case gt == GrantRefresh || gt == GrantCode || gt == "client_credentials":
		rep = oauthError("unsupported_grant_type", fmt.Sprintf("doppel's fake token endpoint takes a service account's JWT (urn:ietf:params:oauth:grant-type:jwt-bearer), not grant_type %s", gt))
	default:
		rep = oauthError("unsupported_grant_type", "Invalid grant_type: "+gt)
	}
	rep.Request = rec
	return rep
}

func (a *Auth) verifyAssertion(assertion string) (string, string, error) {
	parts := strings.Split(assertion, ".")
	if len(parts) != 3 {
		return "", "", &grantError{"invalid_grant", "Invalid JWT: the assertion is not a JWT."}
	}
	var header struct {
		Alg string `json:"alg"`
	}
	var claims struct {
		Iss    string `json:"iss"`
		Scope  string `json:"scope"`
		Aud    any    `json:"aud"`
		Exp    int64  `json:"exp"`
		Iat    int64  `json:"iat"`
		Sub    string `json:"sub"`
		Target string `json:"target_audience"`
	}
	hb, err1 := b64.DecodeString(parts[0])
	cb, err2 := b64.DecodeString(parts[1])
	if err1 != nil || err2 != nil || json.Unmarshal(hb, &header) != nil || json.Unmarshal(cb, &claims) != nil {
		return "", "", &grantError{"invalid_grant", "Invalid JWT: the header or claim set is not base64url JSON."}
	}
	if header.Alg != "RS256" {
		return "", "", &grantError{"invalid_grant", fmt.Sprintf("Invalid JWT: alg %q is not RS256.", header.Alg)}
	}
	project := ""
	for p := range a.projects {
		if claims.Iss == ClientEmail(p) {
			project = p
		}
	}
	if project == "" {
		return "", "", &grantError{"invalid_grant", "Invalid grant: account not found"}
	}
	sig, err := b64.DecodeString(parts[2])
	if err != nil {
		return "", "", &grantError{"invalid_grant", "Invalid JWT Signature."}
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(&PrivateKey.PublicKey, crypto.SHA256, sum[:], sig) != nil {
		return "", "", &grantError{"invalid_grant", "Invalid JWT Signature."}
	}
	aud, _ := claims.Aud.(string)
	if !slices.Contains(googleAudiences, aud) && !slices.Contains(a.tokenURLs, aud) {
		return "", "", &grantError{"invalid_grant", fmt.Sprintf("Invalid JWT: aud %q is not the token endpoint, https://oauth2.googleapis.com/token.", aud)}
	}
	now := a.clock().Unix()
	if claims.Iat == 0 || claims.Exp == 0 || claims.Exp-claims.Iat > 3600 || claims.Exp <= now || claims.Iat > now+300 {
		return "", "", &grantError{"invalid_grant", "Invalid JWT: Token must be a short-lived token (60 minutes) and in a reasonable timeframe. Check your iat and exp values in the JWT claim."}
	}
	if claims.Sub != "" && claims.Sub != claims.Iss {
		return "", "", &grantError{"unauthorized_client", "Client is unauthorized to retrieve access tokens using this method, or client not authorized for any of the scopes requested. (doppel's fake does not do domain-wide delegation)"}
	}
	if claims.Target != "" {
		return "", "", &grantError{"invalid_request", "doppel's fake FCM token endpoint issues access tokens, not ID tokens (target_audience)"}
	}
	if strings.TrimSpace(claims.Scope) == "" {
		return "", "", &grantError{"invalid_scope", "Invalid OAuth scope or ID token audience provided."}
	}
	return project, strings.Join(strings.Fields(claims.Scope), " "), nil
}

var tokenSecret = []byte("doppel fake fcm access tokens v1")

const serviceAccountPrefix = "ya29.doppel."

func serviceAccountToken(project, scope string) string {
	body := b64.EncodeToString([]byte(project + "\n" + scope))
	m := hmac.New(sha256.New, tokenSecret)
	m.Write([]byte(body))
	return serviceAccountPrefix + body + "." + b64.EncodeToString(m.Sum(nil))
}

type Identity struct {
	Project string
	Email   string
	Sub     string
	Name    string
	Scopes  []string
	User    bool
	Client  string
	Expires time.Time
}

var ErrNotIssued = errors.New("not an access token doppel's fake issued")

var ErrRevoked = errors.New("the access token was revoked")

var ErrExpired = errors.New("the access token expired")

func (a *Auth) Check(tok string) (Identity, error) {
	if rest, ok := strings.CutPrefix(tok, serviceAccountPrefix); ok {
		body, mac, ok := strings.Cut(rest, ".")
		if !ok {
			return Identity{}, ErrNotIssued
		}
		m := hmac.New(sha256.New, tokenSecret)
		m.Write([]byte(body))
		got, err := b64.DecodeString(mac)
		if err != nil || !hmac.Equal(got, m.Sum(nil)) {
			return Identity{}, ErrNotIssued
		}
		raw, _ := b64.DecodeString(body)
		project, scope, _ := strings.Cut(string(raw), "\n")
		now := a.clock().Unix()
		a.mu.Lock()
		issued, known := a.saIssued[tok]
		a.mu.Unlock()
		if !known {
			issued = now
		}
		id := Identity{Project: project, Email: ClientEmail(project), Sub: ClientEmail(project), Scopes: strings.Fields(scope),
			Expires: time.Unix(issued+AccessTokenLifetime, 0).UTC()}
		if now >= issued+AccessTokenLifetime {
			return id, ErrExpired
		}
		return id, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	g := a.data.Access[tok]
	if g == nil {
		return Identity{}, ErrNotIssued
	}
	if g.Revoked {
		return Identity{}, ErrRevoked
	}
	id := Identity{Email: g.Email, Sub: g.Sub, Name: g.Name, Scopes: strings.Fields(g.Scope), User: true, Client: g.Client,
		Expires: time.Unix(g.Issued+AccessTokenLifetime, 0).UTC()}
	if a.clock().Unix() >= g.Issued+AccessTokenLifetime {
		return id, ErrExpired
	}
	return id, nil
}

func clientID(r *http.Request, form url.Values) string {
	if id, _, ok := r.BasicAuth(); ok {
		if u, err := url.QueryUnescape(id); err == nil {
			return u
		}
		return id
	}
	return form.Get("client_id")
}

func (a *Auth) userGrant(r *http.Request, form url.Values) Reply {
	client := clientID(r, form)
	if client == "" {
		return oauthError("invalid_request", "Could not determine client ID from request.")
	}
	if form.Get("grant_type") == GrantRefresh {
		g := a.data.Refresh[form.Get("refresh_token")]
		if g == nil || g.Revoked || g.Client != client {
			return oauthError("invalid_grant", "Token has been expired or revoked.")
		}
		scope := g.Scope
		if s := form.Get("scope"); s != "" {
			for _, want := range strings.Fields(s) {
				if !slices.Contains(strings.Fields(g.Scope), want) {
					return oauthError("invalid_scope", "Some requested scopes were invalid. {invalid=["+want+"]}")
				}
			}
			scope = strings.Join(strings.Fields(s), " ")
		}
		access := a.issueAccess(g, scope, form.Get("refresh_token"))
		out := map[string]any{"access_token": access, "expires_in": AccessTokenLifetime, "scope": scope, "token_type": "Bearer"}
		if slices.Contains(strings.Fields(scope), "openid") {
			out["id_token"] = a.idToken(g, access, false)
		}
		rep := jsonReply(200, out)
		rep.Response = redacted(out)
		return rep
	}
	code := form.Get("code")
	g := a.data.Codes[code]
	switch {
	case code == "":
		return oauthError("invalid_request", "Missing required parameter: code")
	case g == nil || g.Client != client:
		return oauthError("invalid_grant", "Malformed auth code.")
	case g.Used:
		for _, t := range g.Tokens {
			a.revoke(t)
		}
		return oauthError("invalid_grant", "Bad Request")
	case form.Get("redirect_uri") != g.RedirectURI:
		return oauthError("redirect_uri_mismatch", "Bad Request")
	}
	if g.Challenge != "" {
		v := form.Get("code_verifier")
		want := v
		if g.Method == "S256" {
			sum := sha256.Sum256([]byte(v))
			want = b64.EncodeToString(sum[:])
		}
		if v == "" {
			return oauthError("invalid_grant", "Missing code verifier.")
		}
		if want != g.Challenge {
			return oauthError("invalid_grant", "Invalid code verifier.")
		}
	}
	g.Used = true
	out := map[string]any{"expires_in": AccessTokenLifetime, "scope": g.Scope, "token_type": "Bearer"}
	refresh := ""
	if g.Offline {
		refresh = fmt.Sprintf("1//0doppel%016d", a.next())
		rg := *g
		rg.Tokens, rg.Used = nil, false
		a.data.Refresh[refresh] = &rg
		out["refresh_token"] = refresh
		g.Tokens = append(g.Tokens, refresh)
	}
	access := a.issueAccess(g, g.Scope, refresh)
	g.Tokens = append(g.Tokens, access)
	out["access_token"] = access
	if slices.Contains(strings.Fields(g.Scope), "openid") {
		out["id_token"] = a.idToken(g, access, true)
	}
	rep := jsonReply(200, out)
	rep.Response = redacted(out)
	return rep
}

func (a *Auth) next() int64 { a.data.Counter++; return a.data.Counter }

func (a *Auth) issueAccess(g *grant, scope, refresh string) string {
	tok := fmt.Sprintf("ya29.a0doppel%016d", a.next())
	ag := *g
	ag.Scope, ag.Refresh, ag.Tokens, ag.Used = scope, refresh, nil, false
	ag.Challenge, ag.Method, ag.Nonce = "", "", ""
	ag.Issued = a.clock().Unix()
	a.data.Access[tok] = &ag
	return tok
}

func (a *Auth) revoke(tok string) bool {
	if g := a.data.Access[tok]; g != nil {
		g.Revoked = true
		return true
	}
	if g := a.data.Refresh[tok]; g != nil {
		g.Revoked = true
		for _, ag := range a.data.Access {
			if ag.Refresh == tok {
				ag.Revoked = true
			}
		}
		return true
	}
	return false
}

func redacted(out map[string]any) map[string]any {
	rec := map[string]any{}
	for k, v := range out {
		switch k {
		case "access_token", "refresh_token", "id_token":
			rec[k] = "[redacted]"
		default:
			rec[k] = v
		}
	}
	return rec
}

func (a *Auth) idToken(g *grant, access string, withNonce bool) string {
	now := a.clock().Unix()
	sum := sha256.Sum256([]byte(access))
	claims := map[string]any{"iss": "https://accounts.google.com", "azp": g.Client, "aud": g.Client, "sub": g.Sub,
		"at_hash": b64.EncodeToString(sum[:16]), "iat": now, "exp": now + 3600}
	scopes := strings.Fields(g.Scope)
	if slices.Contains(scopes, "email") || slices.Contains(scopes, "https://www.googleapis.com/auth/userinfo.email") {
		claims["email"], claims["email_verified"] = g.Email, true
	}
	if g.Name != "" && (slices.Contains(scopes, "profile") || slices.Contains(scopes, "https://www.googleapis.com/auth/userinfo.profile")) {
		claims["name"] = g.Name
	}
	if withNonce && g.Nonce != "" {
		claims["nonce"] = g.Nonce
	}
	return signJWT(claims)
}

const SigningKeyID = "doppel0google0sign0in0key00000001"

func signJWT(claims map[string]any) string {
	h, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": SigningKeyID, "typ": "JWT"})
	c, _ := json.Marshal(claims)
	input := b64.EncodeToString(h) + "." + b64.EncodeToString(c)
	return input + "." + signJWTInput(input)
}

func signJWTInput(input string) string {
	sum := sha256.Sum256([]byte(input))
	sig, _ := rsa.SignPKCS1v15(nil, PrivateKey, crypto.SHA256, sum[:])
	return b64.EncodeToString(sig)
}
