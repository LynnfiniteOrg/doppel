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

	wrong := strings.Repeat("0", len(h.token))
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/state"},
		{http.MethodHead, "/api/state"},
		{http.MethodGet, "/api/events"},
		{http.MethodGet, "/api/run"},
		{http.MethodPut, "/api/config"},
		{http.MethodPost, "/api/jobs/snapshot"},
		{http.MethodDelete, "/api/scenario"},
	} {
		for _, token := range []string{"", wrong} {
			if r := send(t, h.client, tc.method, h.baseURL+tc.path, token, nil, nil); r.code != http.StatusUnauthorized {
				t.Errorf("%s %s with token %q = %d, want 401", tc.method, tc.path, token, r.code)
			}
		}
	}
	if r := send(t, h.client, http.MethodGet, h.baseURL+"/api/state", "", nil, map[string]string{"Cookie": "doppel_ui_session=" + h.token}); r.code != http.StatusUnauthorized {
		t.Errorf("GET /api/state with only a cookie = %d, want 401", r.code)
	}
	h.expect(t, http.StatusOK, http.MethodGet, "/api/state", nil)
}

// Runs the page's session.js in Node against the real handler. The first event
// stream is ended by the server, so the page has to reconnect.
func TestPageSession(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found")
	}
	a := &app{token: strings.Repeat("ab", 32)}
	a.jobs = newJobManager(a)
	var streams atomic.Int32
	srv := httptest.NewUnstartedServer(nil)
	ui := a.handler(srv.Listener.Addr().String())
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/events" && a.tokenMatches(r.Header.Get("X-Doppel-Token")) && streams.Add(1) == 1 {
			ctx, cancel := context.WithTimeout(r.Context(), 100*time.Millisecond)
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
