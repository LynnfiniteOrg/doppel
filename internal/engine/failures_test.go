package engine

import (
	"net/http"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestExpiredLogin(t *testing.T) {
	call := func(method, path string, status int, credential string) record.Call {
		h := http.Header{}
		if name, value, ok := strings.Cut(credential, ":"); ok {
			h.Set(name, value)
		}
		return record.Call{Service: "app", Kind: record.Response, Method: method, Path: path, Status: status, Traffic: &record.Traffic{Path: path, Headers: h}}
	}
	const token, cookie, admin = "Authorization:Bearer a", "Cookie:sid=a", "Authorization:Bearer admin"
	login := call("POST", "/login", 200, "")
	get := func(status int, credential string) record.Call { return call("GET", "/orders", status, credential) }
	for name, tc := range map[string]struct {
		calls []record.Call
		want  string
	}{
		"bearer token":                 {[]record.Call{login, get(200, token), get(200, token), get(401, token), get(401, token)}, "GET /orders"},
		"cookie":                       {[]record.Call{login, get(200, cookie), get(200, cookie), get(401, cookie)}, "GET /orders"},
		"different records":            {[]record.Call{login, call("GET", "/orders/1", 200, token), call("GET", "/orders/2", 200, token), call("GET", "/orders/3", 401, token)}, "GET /orders/:id"},
		"harmless requests in between": {[]record.Call{call("GET", "/health", 200, ""), get(200, token), get(200, token), call("GET", "/health", 200, ""), get(401, token)}, "GET /orders"},
		"logout":                       {[]record.Call{login, get(200, token), get(200, token), call("POST", "/logout", 204, token), get(401, token)}, ""},
		"logout without a credential":  {[]record.Call{login, get(200, token), get(200, token), call("POST", "/logout", 204, ""), get(401, token)}, ""},
		"second logout":                {[]record.Call{login, get(200, token), get(200, token), call("DELETE", "/sessions/1", 204, token), get(200, token), call("DELETE", "/sessions/2", 204, token), get(401, token)}, ""},
		"an admin revokes the login":   {[]record.Call{login, get(200, token), get(200, token), call("POST", "/users/7/disable", 200, admin), get(401, token)}, ""},
		"one-time token":               {[]record.Call{get(200, token), get(401, token)}, ""},
		"never allowed":                {[]record.Call{call("GET", "/me", 200, token), call("GET", "/me", 200, token), call("GET", "/admin", 401, token)}, ""},
		"no credential":                {[]record.Call{get(200, token), get(200, token), get(401, "")}, ""},
		"works again":                  {[]record.Call{get(200, token), get(200, token), get(401, token), get(200, token)}, ""},
		"other failures":               {[]record.Call{get(200, token), get(200, token), get(403, token), get(500, token)}, ""},
	} {
		if got := expiredLogin(tc.calls); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestOutcomeWarnings(t *testing.T) {
	ok, bad := &RunResult{OK: true}, &RunResult{ExitCode: 1}
	for name, tc := range map[string]struct {
		s    ScenarioCheckResult
		want string
	}{
		"clean":           {ScenarioCheckResult{Base: ok, Branch: ok, Control: ok}, ""},
		"only base":       {ScenarioCheckResult{Base: bad, Branch: ok, Control: bad}, "failed in base (exit 1) and passed in branch"},
		"only branch":     {ScenarioCheckResult{Base: ok, Branch: bad}, ""},
		"flaky but same":  {ScenarioCheckResult{Base: ok, Branch: ok, Control: bad}, "base: exit 0, control: exit 1"},
		"one side errors": {ScenarioCheckResult{Base: &RunResult{OK: true, refused: "GET / returned 404"}, Branch: ok}, ""},
	} {
		got := strings.Join(outcomeWarnings(&tc.s), "\n")
		if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
