package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTokenRequiredOnlyForAPI(t *testing.T) {
	h := setupTestUI(t)
	defer h.close(t)

	for _, path := range []string{"/", "/?token=" + h.token, "/session.js", "/app.js", "/style.css"} {
		resp, err := h.client.Get(h.baseURL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || len(resp.Header.Values("Set-Cookie")) != 0 {
			t.Errorf("GET %s = %d, Set-Cookie %q", path, resp.StatusCode, resp.Header.Values("Set-Cookie"))
		}
		if r := send(t, h.client, http.MethodGet, h.baseURL+path, h.token, nil, nil); strings.Contains(r.body, h.token) {
			t.Errorf("GET %s contains the token", path)
		}
	}

	unauthorized := &http.Client{Timeout: 10 * time.Second}
	apiRoutes := 0
	for pattern := range (&app{jobs: &jobManager{}}).routes() {
		method, path, _ := strings.Cut(pattern, " ")
		if !strings.HasPrefix(path, "/api/") {
			continue
		}
		apiRoutes++
		for _, tc := range []struct {
			name, query, token string
			headers            map[string]string
		}{
			{name: "no token"},
			{name: "wrong token", token: strings.Repeat("0", len(h.token))},
			{name: "token in the query", query: "?token=" + h.token},
			{name: "token in a cookie", headers: map[string]string{"Cookie": "doppel_ui_session=" + h.token}},
		} {
			if r := send(t, unauthorized, method, h.baseURL+path+tc.query, tc.token, nil, tc.headers); r.code != http.StatusUnauthorized {
				t.Errorf("%s with %s = %d, want 401", pattern, tc.name, r.code)
				break
			}
		}
	}
	if apiRoutes == 0 {
		t.Fatal("no /api/ routes registered")
	}
	h.expect(t, http.StatusOK, http.MethodGet, "/api/state", nil)
}

func TestPageSessionReloadsAndReconnects(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found")
	}
	a := &app{token: strings.Repeat("ab", 32)}
	a.jobs = newJobManager(a)
	const firstStreamLasts = 100 * time.Millisecond
	var streams atomic.Int32
	srv := httptest.NewUnstartedServer(nil)
	ui := a.handler(srv.Listener.Addr().String())
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/events" && a.tokenMatches(r.Header.Get("X-Doppel-Token")) && streams.Add(1) == 1 {
			ctx, cancel := context.WithTimeout(r.Context(), firstStreamLasts)
			defer cancel()
			r = r.WithContext(ctx)
		}
		ui.ServeHTTP(w, r)
	})
	srv.Start()
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "testdata/session.mjs", srv.URL, a.token).CombinedOutput()
	if err != nil {
		t.Fatalf("session.mjs: %v\n%s", err, out)
	}
}
