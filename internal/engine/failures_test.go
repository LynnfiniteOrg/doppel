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
	const token, second, cookie, admin = "Authorization:Bearer a", "Authorization:Bearer b", "Cookie:sid=a", "Authorization:Bearer admin"
	login := call("POST", "/login", 200, "")
	get := func(status int, credential string) record.Call { return call("GET", "/orders", status, credential) }
	logout := func(credential string) record.Call { return call("POST", "/logout", 204, credential) }
	patch := func(id string, status int) record.Call { return call("PATCH", "/orders/"+id, status, token) }
	tracked := func(status int, n string) record.Call { return get(status, "Cookie:sid=a; seen="+n) }
	both := func(status int, locale string) record.Call {
		c := get(status, token)
		c.Traffic.Headers.Set("Cookie", "locale="+locale)
		return c
	}
	for name, tc := range map[string]struct {
		calls []record.Call
		want  string
	}{
		"bearer token":                      {[]record.Call{login, get(200, token), get(200, token), get(401, token), get(401, token)}, "GET /orders"},
		"cookie":                            {[]record.Call{login, get(200, cookie), get(200, cookie), get(401, cookie)}, "GET /orders"},
		"a cookie that rotates":             {[]record.Call{tracked(200, "1"), tracked(200, "2"), tracked(200, "3"), tracked(401, "4")}, "GET /orders"},
		"writes to many records":            {[]record.Call{patch("1", 200), patch("2", 200), patch("3", 200), patch("4", 401)}, "PATCH /orders/:id"},
		"only new endpoints":                {[]record.Call{get(200, token), get(200, token), call("GET", "/export", 401, token), call("GET", "/report", 401, token)}, "GET /report"},
		"worked once":                       {[]record.Call{get(200, token), call("GET", "/me", 200, token), call("GET", "/health", 200, ""), get(401, token)}, "GET /orders"},
		"public page after it":              {[]record.Call{get(200, token), get(200, token), get(401, token), call("GET", "/health", 200, token)}, "GET /orders"},
		"new endpoints, then a public page": {[]record.Call{get(200, token), get(200, token), call("GET", "/export", 401, token), call("GET", "/", 200, token), call("GET", "/report", 401, token), call("GET", "/", 200, token)}, "GET /report"},
		"writes called sessions":            {[]record.Call{call("POST", "/sessions", 201, token), call("POST", "/sessions", 201, token), call("POST", "/sessions", 201, token), call("POST", "/sessions", 401, token)}, "POST /sessions"},
		"another cookie beside a token":     {[]record.Call{both(200, "en"), both(200, "en"), both(401, "fr")}, "GET /orders"},
		"logout, then a public page":        {[]record.Call{login, get(200, token), get(200, token), logout(token), call("GET", "/", 200, token), get(401, token)}, ""},
		"unusual logout by two users":       {[]record.Call{get(200, token), get(200, token), get(200, second), get(200, second), call("DELETE", "/auth", 204, token), get(401, token), get(200, second), call("DELETE", "/auth", 204, second), get(401, second)}, ""},
		"an admin closes two accounts":      {[]record.Call{get(200, token), get(200, token), get(200, second), get(200, second), call("POST", "/users/1/close", 200, admin), get(401, token), get(200, second), call("POST", "/users/2/close", 200, admin), get(401, second)}, ""},
		"logout":                            {[]record.Call{login, get(200, token), get(200, token), logout(token), get(401, token)}, ""},
		"logout by a link":                  {[]record.Call{login, get(200, token), get(200, token), call("GET", "/sign-out", 200, token), get(401, token)}, ""},
		"logout without a login":            {[]record.Call{login, get(200, token), get(200, token), logout(""), get(401, token)}, ""},
		"logging out twice":                 {[]record.Call{login, get(200, token), get(200, token), logout(token), get(401, token), login, get(200, second), get(200, second), logout(second), get(401, second)}, ""},
		"the same cookie logs out twice":    {[]record.Call{get(200, cookie), get(200, cookie), logout(cookie), get(401, cookie), login, get(200, cookie), logout(cookie), get(401, cookie)}, ""},
		"ending sessions one by one":        {[]record.Call{login, get(200, token), get(200, token), call("DELETE", "/sessions/1", 204, token), get(200, token), call("DELETE", "/sessions/2", 204, token), get(401, token)}, ""},
		"an admin closes the account":       {[]record.Call{login, get(200, token), get(200, token), call("POST", "/users/7/close", 200, admin), get(401, token)}, ""},
		"one-time token":                    {[]record.Call{get(200, token), get(401, token)}, ""},
		"never allowed":                     {[]record.Call{call("GET", "/me", 200, token), call("GET", "/me", 200, token), call("GET", "/admin", 401, token)}, ""},
		"no credential":                     {[]record.Call{get(200, token), get(200, token), get(401, "")}, ""},
		"works again":                       {[]record.Call{get(200, token), get(200, token), get(401, token), get(200, token)}, ""},
		"other failures":                    {[]record.Call{get(200, token), get(200, token), get(403, token), get(500, token)}, ""},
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
		"expired":         {ScenarioCheckResult{Base: &RunResult{OK: true, expired: "GET /x"}, Branch: &RunResult{OK: true, expired: "GET /x"}}, "outlived its login"},
		"expected errors": {ScenarioCheckResult{Base: &RunResult{OK: true, replayed: true, refused: "GET / returned 404"}, Branch: &RunResult{OK: true, replayed: true, refused: "GET / returned 404"}}, ""},
		"never reached":   {ScenarioCheckResult{Base: &RunResult{OK: true, Stray: 1}, Branch: &RunResult{OK: true, Stray: 1}}, "never reached the app"},
		"expected 401":    {ScenarioCheckResult{Base: &RunResult{OK: true, replayed: true, expired: "GET /x"}, Branch: &RunResult{OK: true, replayed: true, expired: "GET /x"}}, ""},
		"one side errors": {ScenarioCheckResult{Base: &RunResult{OK: true, refused: "GET / returned 404"}, Branch: ok}, ""},
	} {
		got := strings.Join(outcomeWarnings(&tc.s), "\n")
		if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestFailureAdviceFitsTheScenario(t *testing.T) {
	bad := RunResult{ExitCode: 1}
	died, replayed := RunResult{AppExited: true}, RunResult{ExitCode: 1, replayed: true}
	for name, tc := range map[string]struct {
		run           RunResult
		want, without string
	}{
		"command": {bad, "scenarios.s.exit_code", "--keep"},
		"replay":  {replayed, "step that failed", "exit_code"},
		"app":     {died, "--keep", "exit_code"},
	} {
		got := bothFailed("s", &tc.run, &tc.run).Error()
		if !strings.Contains(got, tc.want) || strings.Contains(got, tc.without) {
			t.Errorf("%s: %q", name, got)
		}
	}
	met := unreliableControl(&RunResult{OK: true, ExitCode: 7, ExpectedExitCode: 7}, &RunResult{ExpectedExitCode: 7}).Error()
	if !strings.Contains(met, "base: exit 7, control: exit 0, not the expected 7") {
		t.Error(met)
	}
}
