package outbound

import (
	"bufio"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func echo(t *testing.T, mark string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s %s %s %s %s", mark, r.Method, r.Host, r.URL.RequestURI(), body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func envClient(env map[string]string) *http.Client {
	proxy := func(r *http.Request) (*url.URL, error) {
		host := r.URL.Hostname()
		for _, h := range strings.Split(env["NO_PROXY"], ",") {
			if h == "*" || strings.EqualFold(h, host) {
				return nil, nil
			}
		}
		return url.Parse(env["HTTP_PROXY"])
	}
	return &http.Client{Transport: &http.Transport{Proxy: proxy}}
}

func get(t *testing.T, c *http.Client, method, u, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, u, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestRoutesStableHosts(t *testing.T) {
	p, rec, path := start(t)
	srv := echo(t, "fake")
	p.Route("doppel-fake-probe:80", strings.TrimPrefix(srv.URL, "http://"))
	env := p.Env()
	if env[RoutesVar] != "doppel-fake-probe:80="+strings.TrimPrefix(srv.URL, "http://") {
		t.Fatalf("%s = %q", RoutesVar, env[RoutesVar])
	}
	c := envClient(env)
	for _, tc := range []struct{ method, url, body, want string }{
		{"POST", "http://doppel-fake-probe/hooks?x=1", "hi", "fake POST doppel-fake-probe /hooks?x=1 hi"},
		{"GET", "http://doppel-fake-probe:80/p", "", "fake GET doppel-fake-probe:80 /p "},
		{"GET", "http://DOPPEL-FAKE-PROBE./up", "", "fake GET DOPPEL-FAKE-PROBE. /up "},
	} {
		if status, got := get(t, c, tc.method, tc.url, tc.body); status != 200 || got != tc.want {
			t.Errorf("%s %s: %d %q, want %q", tc.method, tc.url, status, got, tc.want)
		}
	}

	conn, err := net.Dial("tcp", strings.TrimPrefix(env["HTTP_PROXY"], "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "CONNECT doppel-fake-probe:80 HTTP/1.1\r\nHost: doppel-fake-probe:80\r\n\r\n")
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %v %+v", err, resp)
	}
	fmt.Fprint(conn, "GET /tunnel HTTP/1.1\r\nHost: doppel-fake-probe\r\nConnection: close\r\n\r\n")
	resp, err = http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	if string(b) != "fake GET doppel-fake-probe /tunnel " {
		t.Errorf("tunnelled: %q", b)
	}

	if len(p.Hosts()) != 0 || rec.Counts()[Service] != 0 {
		t.Fatalf("routed calls were recorded as blocked: %v", p.Hosts())
	}

	if status, _ := get(t, c, "GET", "http://doppel-fake-probe:8080/x", ""); status != http.StatusForbidden {
		t.Errorf("other port: status %d", status)
	}
	if status, _ := get(t, c, "GET", "http://doppel-fake-other/x", ""); status != http.StatusForbidden {
		t.Errorf("other fake: status %d", status)
	}
	if _, err := c.Get("https://doppel-fake-probe/x"); err == nil {
		t.Error("HTTPS to a stable host should be refused")
	}
	if got := strings.Join(p.Hosts(), " "); got != "doppel-fake-other:80 doppel-fake-probe:443 doppel-fake-probe:8080" {
		t.Fatalf("hosts %q", got)
	}
	rec.Close()
	calls, err := record.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 3 || calls[0].Host != "doppel-fake-probe:8080" || calls[0].Path != "/x" || calls[0].Status != 403 || calls[2].Method != "CONNECT" {
		t.Fatalf("refused calls recorded as %+v", calls)
	}
}

func TestEnvWithoutRoutes(t *testing.T) {
	p, _, _ := start(t)
	keys := slices.Sorted(maps.Keys(p.Env()))
	if got := strings.Join(keys, " "); got != "DOPPEL_OUTBOUND_PROXY HTTPS_PROXY HTTP_PROXY NO_PROXY http_proxy https_proxy no_proxy" {
		t.Fatalf("Env keys %s", got)
	}
}

func TestRoutesArePerProxy(t *testing.T) {
	a, _, _ := start(t)
	b, _, _ := start(t)
	fa, fb := echo(t, "a"), echo(t, "b")
	a.Route("doppel-fake-probe:80", strings.TrimPrefix(fa.URL, "http://"))
	b.Route("doppel-fake-probe:80", strings.TrimPrefix(fb.URL, "http://"))
	for mark, p := range map[string]*Proxy{"a": a, "b": b} {
		if _, got := get(t, envClient(p.Env()), "GET", "http://doppel-fake-probe/", ""); !strings.HasPrefix(got, mark+" ") {
			t.Errorf("proxy %s reached %q", mark, got)
		}
	}
}
