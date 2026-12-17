package stripe

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

const oauthTokenPrefix = "sk_test_doppel_oauth_"

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func oauthError(status int, code, description string) (int, []byte) {
	return status, mustJSON(object{"error": code, "error_description": description})
}

func (f *Fake) authorize(q url.Values, express bool) (string, *apiError) {
	if q.Get("response_type") != "code" {
		return "", fail(400, "invalid_request_error", "", "response_type", "Invalid response_type: must be code")
	}
	client := q.Get("client_id")
	if client == "" {
		return "", fail(400, "invalid_request_error", "", "client_id", "No client_id provided")
	}
	redirect := q.Get("redirect_uri")
	if redirect == "" || !validURL(redirect) {
		return "", fail(400, "invalid_request_error", "", "redirect_uri", "doppel's fake Stripe has no Connect settings to take a redirect_uri from: give one in the authorize URL")
	}
	scope := q.Get("scope")
	if scope == "" {
		scope = "read_only"
	}
	if scope != "read_only" && scope != "read_write" {
		return "", fail(400, "invalid_request_error", "", "scope", fmt.Sprintf("Invalid scope: %s (read_only, read_write)", scope))
	}
	back := url.Values{}
	if s := q.Get("state"); s != "" {
		back.Set("state", s)
	}
	switch outcome := q.Get("outcome"); outcome {
	case "":
	case "denied":
		back.Set("error", "access_denied")
		back.Set("error_description", "The user denied your request")
		return withQuery(redirect, back), nil
	default:
		return "", fail(400, "invalid_request_error", "", "outcome", fmt.Sprintf("doppel's fake Stripe takes outcome=denied or none on the authorize page, not %q", outcome))
	}
	typ := "standard"
	if express {
		typ = "express"
	}
	p := map[string]any{"type": typ}
	user := object{}
	for k, v := range q {
		if strings.HasPrefix(k, "stripe_user[") && strings.HasSuffix(k, "]") {
			user[strings.TrimSuffix(strings.TrimPrefix(k, "stripe_user["), "]")] = v[0]
		}
	}
	if s, ok := user["email"].(string); ok {
		p["email"] = s
	}
	if s, ok := user["country"].(string); ok && shippingCountries[s] {
		p["country"] = s
	}
	if typ == "express" {
		p["capabilities"] = map[string]any{"transfers": map[string]any{"requested": "true"}}
		for _, c := range q["suggested_capabilities[]"] {
			if contains(capabilityNames, c) {
				p["capabilities"].(map[string]any)[c] = map[string]any{"requested": "true"}
			}
		}
	}
	a, apiErr := f.createAccount(p)
	if apiErr != nil {
		return "", apiErr
	}
	if typ == "standard" {
		a["controller"] = object{"is_controller": false, "type": "account"}
	}
	if name, ok := user["business_name"].(string); ok {
		a["business_profile"].(map[string]any)["name"] = name
	}
	a["details_submitted"], a["charges_enabled"], a["payouts_enabled"] = true, true, true
	a[hidden+"oauth"] = true
	code := f.newID("ac")
	f.data.Objects[code] = object{"id": code, "object": hidden + "oauth_code", "account": a["id"], "scope": scope, "client_id": client, "used": false}
	f.emit("account.application.authorized", object{"id": client, "object": "application", "name": nil, ownerKey: a["id"]})
	back.Set("code", code)
	back.Set("scope", scope)
	return withQuery(redirect, back), nil
}

func withQuery(link string, q url.Values) string {
	sep := "?"
	if strings.Contains(link, "?") {
		sep = "&"
	}
	return link + sep + q.Encode()
}

func (f *Fake) oauth(method, path string, p map[string]any) (int, []byte) {
	if method != "POST" || (path != "/oauth/token" && path != "/oauth/deauthorize") {
		return oauthError(404, "invalid_request", fmt.Sprintf("doppel's fake Stripe does not support %s %s", method, path))
	}
	if path == "/oauth/deauthorize" {
		return f.deauthorize(p)
	}
	switch grant := str(p, "grant_type"); grant {
	case "":
		return oauthError(400, "invalid_request", "No grant type specified")
	case "authorization_code":
		code := str(p, "code")
		if code == "" {
			return oauthError(400, "invalid_request", "No authorization code provided")
		}
		c, ok := f.data.Objects[code]
		if !ok || c["object"] != hidden+"oauth_code" {
			return oauthError(400, "invalid_grant", "Authorization code does not exist: "+code)
		}
		if c["used"] == true {
			return oauthError(400, "invalid_grant", "Authorization code already used: "+code)
		}
		account := c["account"].(string)
		if _, ok := f.connected(account); !ok {
			return oauthError(400, "invalid_grant", "Authorization code has been revoked: "+code)
		}
		c["used"] = true
		return 200, f.oauthToken(account, c["scope"].(string))
	case "refresh_token":
		token := str(p, "refresh_token")
		account := strings.TrimPrefix(token, "rt_doppel_")
		a, ok := f.connected(account)
		if !strings.HasPrefix(token, "rt_doppel_") || !ok || a[hidden+"oauth"] != true {
			return oauthError(400, "invalid_grant", "Invalid refresh token: "+token)
		}
		scope := "read_write"
		if s := str(p, "scope"); s != "" {
			scope = s
		}
		return 200, f.oauthToken(account, scope)
	default:
		return oauthError(400, "unsupported_grant_type", "Unsupported grant type: "+grant)
	}
}

func (f *Fake) oauthToken(account, scope string) []byte {
	return mustJSON(object{"access_token": oauthTokenPrefix + account, "livemode": false, "refresh_token": "rt_doppel_" + account,
		"scope": scope, "stripe_publishable_key": "pk_test_doppel_oauth_" + account, "stripe_user_id": account, "token_type": "bearer"})
}

func (f *Fake) deauthorize(p map[string]any) (int, []byte) {
	client, account := str(p, "client_id"), str(p, "stripe_user_id")
	if client == "" {
		return oauthError(400, "invalid_request", "No client_id provided")
	}
	if account == "" {
		return oauthError(400, "invalid_request", "No stripe_user_id provided")
	}
	a, ok := f.connected(account)
	if !ok || a[hidden+"oauth"] != true {
		return oauthError(400, "invalid_client", fmt.Sprintf("Stripe account %s is not connected to client %s", account, client))
	}
	a[hidden+"deauthorized"] = true
	f.emit("account.application.deauthorized", object{"id": client, "object": "application", "name": nil, ownerKey: account})
	return 200, mustJSON(object{"stripe_user_id": account})
}
