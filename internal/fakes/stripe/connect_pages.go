package stripe

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const (
	onboardingPath       = "/connect/setup/"
	expressDashboardPath = "/connect/express/"
)

func connectPage(path string) (page, id string, ok bool) {
	switch {
	case path == "/oauth/authorize":
		return "oauth", "", true
	case path == "/express/oauth/authorize":
		return "oauth-express", "", true
	case strings.HasPrefix(path, onboardingPath) && strings.HasPrefix(strings.TrimPrefix(path, onboardingPath), "acctlink_"):
		return "onboarding", strings.TrimPrefix(path, onboardingPath), true
	case strings.HasPrefix(path, expressDashboardPath) && strings.HasPrefix(strings.TrimPrefix(path, expressDashboardPath), "acct_"):
		return "express", strings.TrimPrefix(path, expressDashboardPath), true
	}
	return "", "", false
}

func (f *Fake) serveConnectPage(w http.ResponseWriter, r *http.Request, recorded chan struct{}) bool {
	page, id, ok := connectPage(r.URL.Path)
	if !ok {
		return false
	}
	var query any
	if len(r.URL.RawQuery) > 0 {
		query = record.Form(r.URL.Query())
	}
	call := record.Call{Service: "stripe", Kind: record.Request, Method: r.Method, Path: r.URL.Path, Query: query}
	f.mu.Lock()
	f.recorded = recorded
	endPage := f.beginPage(id)
	var location, body string
	var apiErr *apiError
	switch {
	case r.Method != "GET":
		apiErr = fail(405, "invalid_request_error", "", "", "doppel's fake Stripe hosted pages answer GET only")
	case page == "oauth" || page == "oauth-express":
		location, apiErr = f.authorize(r.URL.Query(), page == "oauth-express")
	case page == "onboarding":
		location, apiErr = f.onboard(id, r.URL.Query())
	case page == "express":
		if _, found := f.connected(id); !found {
			apiErr = missing("account", id)
		} else {
			body = "<!DOCTYPE html><html><head><title>Express Dashboard</title></head><body><h1>Express Dashboard</h1><p>" +
				html.EscapeString(id) + ": doppel's fake Stripe stands in for the Express Dashboard here; nothing on it is simulated.</p></body></html>"
		}
	}
	endPage()
	f.recorded = nil
	f.mu.Unlock()
	w.Header().Set("Doppel-Service", "fake stripe")
	switch {
	case apiErr != nil:
		out := writeJSON(w, apiErr.status, apiErr.body)
		call.Status = apiErr.status
		call.Response = record.Body("application/json", out)
	case body != "":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(body))
		call.Status = http.StatusOK
		call.Response = body
	default:
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusSeeOther)
		call.Status = http.StatusSeeOther
		call.Response = object{"location": location}
	}
	f.rec.Add(call)
	return true
}

func (f *Fake) onboard(id string, q url.Values) (string, *apiError) {
	link, ok := f.data.Objects[id]
	if !ok || link["object"] != "account_link" {
		return "", fail(404, "invalid_request_error", "resource_missing", "", fmt.Sprintf("No such account link: '%s'", id))
	}
	outcome := q.Get("outcome")
	if outcome != "" && outcome != "complete" && outcome != "incomplete" && outcome != "refresh" {
		return "", fail(400, "invalid_request_error", "", "outcome", fmt.Sprintf("doppel's fake Stripe takes outcome=complete, incomplete or refresh on an account link, not %q", outcome))
	}
	if link[hidden+"used"] == true || outcome == "refresh" {
		refresh, _ := link["refresh_url"].(string)
		if refresh == "" {
			return "", fail(400, "invalid_request_error", "", "refresh_url", "This account link has expired or was already visited, and has no refresh_url to go to.")
		}
		link[hidden+"used"] = true
		return refresh, nil
	}
	ret, _ := link["return_url"].(string)
	if ret == "" {
		return "", fail(400, "invalid_request_error", "", "return_url", "This account link has no return_url to go back to.")
	}
	a, ok := f.connected(link["account"].(string))
	if !ok {
		return "", fail(400, "invalid_request_error", "", "account", fmt.Sprintf("The account %s of this account link no longer exists.", link["account"]))
	}
	link[hidden+"used"] = true
	if outcome == "incomplete" || onboarded(a) || link["type"] == "account_update" {
		return ret, nil
	}
	f.completeOnboarding(a)
	return ret, nil
}

func (f *Fake) completeOnboarding(a object) {
	before := f.views(a)
	caps := map[string]views{}
	var names []string
	for _, name := range capabilityNames {
		if c, ok := a[hidden+"capabilities"].(map[string]any)[name].(map[string]any); ok && c["requested"] == true {
			caps[name] = f.views(f.capabilityObject(a, name))
			names = append(names, name)
		}
	}
	a["details_submitted"], a["charges_enabled"], a["payouts_enabled"] = true, true, true
	f.emitChange("account.updated", a, before)
	for _, name := range names {
		f.emitChange("capability.updated", f.capabilityObject(a, name), caps[name])
	}
}

func (f *Fake) pageOwner(id string) string {
	if o, ok := f.data.Objects[id]; ok {
		s, _ := o[ownerKey].(string)
		return s
	}
	return ""
}

func validURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func oauthPath(path string) bool {
	return path == "/oauth/authorize" || path == "/express/oauth/authorize" || path == "/oauth/token" || path == "/oauth/deauthorize"
}

func (f *Fake) serveWrongHost(w http.ResponseWriter, r *http.Request) bool {
	host := fake.RequestHost(r)
	var e *apiError
	switch {
	case host == "connect.stripe.com" && !oauthPath(r.URL.Path):
		e = fail(404, "invalid_request_error", "", "", fmt.Sprintf("Unrecognized request URL (%s: %s). connect.stripe.com serves Connect's OAuth (/oauth/authorize, /oauth/token, /oauth/deauthorize); the API is on api.stripe.com.", r.Method, r.URL.Path))
	case host == "api.stripe.com" && oauthPath(r.URL.Path):
		e = fail(404, "invalid_request_error", "", "", fmt.Sprintf("Unrecognized request URL (%s: %s). Connect's OAuth is on connect.stripe.com.", r.Method, r.URL.Path))
	default:
		return false
	}
	var query any
	if len(r.URL.RawQuery) > 0 {
		query = record.Form(r.URL.Query())
	}
	call := record.Call{Service: "stripe", Kind: record.Request, Method: r.Method, Path: r.URL.Path, Query: query, Status: e.status}
	call.NoteIdempotencyKey(r.Header)
	call.Response = record.Body("application/json", writeJSON(w, e.status, e.body))
	f.rec.Add(call)
	return true
}
