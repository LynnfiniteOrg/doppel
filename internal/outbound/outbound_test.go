package outbound

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func start(t *testing.T) (*Proxy, *record.Recorder, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "calls.jsonl")
	rec, err := record.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Start(rec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.Close()
		rec.Close()
	})
	return p, rec, path
}

func client(t *testing.T, p *Proxy) *http.Client {
	u, err := url.Parse(p.Env()["HTTPS_PROXY"])
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u)}}
}

func TestBlocksAndRecordsOtherHosts(t *testing.T) {
	p, rec, path := start(t)
	c := client(t, p)
	resp, err := c.Post("http://api.example.test/v1/track?a=1", "application/json", strings.NewReader(`{"event":"booked"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get("Doppel-Service") != "outbound" {
		t.Fatalf("plain HTTP call: status %d, want 403 from doppel", resp.StatusCode)
	}
	if _, err := c.Get("https://Secure.Example.test/v1/x"); err == nil {
		t.Fatal("HTTPS call through the proxy should fail")
	}
	if got := p.Calls(); len(got) != 2 || got["api.example.test:80"] != 1 || got["secure.example.test:443"] != 1 {
		t.Fatalf("calls by host %v", got)
	}
	if got := strings.Join(p.Hosts(), " "); got != "api.example.test:80 secure.example.test:443" {
		t.Fatalf("hosts %q", got)
	}
	rec.Close()
	calls, err := record.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 {
		t.Fatalf("want 2 recorded calls, got %+v", calls)
	}
	post, connect := calls[0], calls[1]
	body, _ := post.Request.(map[string]any)
	query, _ := post.Query.(map[string]any)
	if post.Service != Service || post.Method != "POST" || post.Host != "api.example.test:80" || post.Path != "/v1/track" || body["event"] != "booked" || query["a"] != "1" || post.Status != 403 {
		t.Fatalf("plain HTTP call recorded as %+v", post)
	}
	if connect.Service != Service || connect.Method != "CONNECT" || connect.Host != "secure.example.test:443" || connect.Path != "" || connect.Request != nil {
		t.Fatalf("HTTPS call recorded as %+v", connect)
	}
}

func TestPassesLoopbackOn(t *testing.T) {
	p, rec, _ := start(t)
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "plain "+r.URL.Path) }))
	defer plain.Close()
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "tls "+r.URL.Path) }))
	defer tls.Close()

	c := client(t, p)
	c.Transport.(*http.Transport).TLSClientConfig = tls.Client().Transport.(*http.Transport).TLSClientConfig
	for _, tc := range []struct{ url, want string }{
		{plain.URL + "/a", "plain /a"},
		{strings.Replace(plain.URL, "127.0.0.1", "localhost", 1) + "/b", "plain /b"},
		{tls.URL + "/c", "tls /c"},
	} {
		resp, err := c.Get(tc.url)
		if err != nil {
			t.Fatalf("%s: %v", tc.url, err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) != tc.want {
			t.Fatalf("%s: got %q, want %q", tc.url, b, tc.want)
		}
	}
	if len(p.Hosts()) != 0 || rec.Counts()[Service] != 0 {
		t.Fatalf("loopback calls were recorded as blocked: %v", p.Hosts())
	}
}

func TestProbesAreStrays(t *testing.T) {
	p, rec, _ := start(t)
	resp, err := http.Get(p.Env()["DOPPEL_OUTBOUND_PROXY"] + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || rec.Strays() != 1 || len(rec.Counts()) != 0 {
		t.Fatalf("probe: status %d, strays %d, calls %v", resp.StatusCode, rec.Strays(), rec.Counts())
	}
}

func TestLoopback(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost": true, "LOCALHOST.": true, "app.localhost": true, "127.0.0.1": true, "127.1.2.3": true,
		"::1": true, "[::1]": true, "0.0.0.0": true, "::": true,
		"example.com": false, "10.0.0.1": false, "localhost.example.com": false, "2001:db8::1": false,
	} {
		if Loopback(host) != want {
			t.Errorf("Loopback(%q) = %v, want %v", host, !want, want)
		}
	}
}
