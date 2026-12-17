package outbound

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/certs"
)

func tlsEcho(t *testing.T, names ...string) (addr string, roots *x509.CertPool) {
	t.Helper()
	a, err := certs.Load(filepath.Join(t.TempDir(), "tls"))
	if err != nil {
		t.Fatal(err)
	}
	root, err := a.Root(names, time.Now(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{TLSConfig: root.Config(names), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s %s %s %s %s", r.Proto, r.Method, r.Host, r.URL.RequestURI(), body)
	})}
	go srv.ServeTLS(l, "", "")
	t.Cleanup(func() { srv.Close() })
	roots = x509.NewCertPool()
	roots.AddCert(root.Certificate())
	return l.Addr().String(), roots
}

func TestRoutesTLS(t *testing.T) {
	p, rec, _ := start(t)
	addr, roots := tlsEcho(t, "api.stripe.com", "*.s3.*.amazonaws.com")
	p.Route("api.stripe.com:443", addr)
	p.Route("*.s3.*.amazonaws.com:443", addr)
	p.Trust("/run/doppel-ca.pem")
	env := p.Env()
	for _, k := range TrustVars {
		if env[k] != "/run/doppel-ca.pem" {
			t.Errorf("%s = %q", k, env[k])
		}
	}
	if got := env[RoutesVar]; got != "api.stripe.com:443="+addr+",*.s3.*.amazonaws.com:443="+addr {
		t.Errorf("%s = %q", RoutesVar, got)
	}
	proxy, _ := url.Parse(env["HTTPS_PROXY"])
	for _, h2 := range []bool{false, true} {
		tr := &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: &tls.Config{RootCAs: roots}, ForceAttemptHTTP2: h2}
		c := &http.Client{Transport: tr}
		proto := "HTTP/1.1"
		if h2 {
			proto = "HTTP/2.0"
		}
		for u, want := range map[string]string{
			"https://api.stripe.com/v1/charges?x=1":             proto + " POST api.stripe.com /v1/charges?x=1 amount=1",
			"https://API.Stripe.com./v1/charges":                proto + " POST API.Stripe.com. /v1/charges amount=1",
			"https://invoices.s3.eu-west-1.amazonaws.com/a.pdf": proto + " POST invoices.s3.eu-west-1.amazonaws.com /a.pdf amount=1",
		} {
			if status, body := get(t, c, "POST", u, "amount=1"); status != 200 || body != want {
				t.Errorf("%s: %d %q, want %q", u, status, body, want)
			}
		}
		tr.CloseIdleConnections()
	}
	conn, err := net.Dial("tcp", proxy.Host)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "POST https://api.stripe.com/v1/refunds HTTP/1.1\r\nHost: api.stripe.com\r\nContent-Length: 3\r\nConnection: close\r\n\r\nabc")
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	conn.Close()
	if resp.StatusCode != 200 || string(b) != "HTTP/1.1 POST api.stripe.com /v1/refunds abc" {
		t.Errorf("absolute https: %d %q", resp.StatusCode, b)
	}
	if rec.Counts()[Service] != 0 {
		t.Fatalf("blocked %v", p.Hosts())
	}
	c := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: &tls.Config{RootCAs: roots}}}
	for _, u := range []string{"https://api.twilio.com/x", "https://api.stripe.com:8443/x", "https://s3.amazonaws.com/x", "https://a.b.s3.us-east-1.amazonaws.com/x"} {
		if _, err := c.Get(u); err == nil || !strings.Contains(err.Error(), "Forbidden") {
			t.Errorf("%s: %v, want the proxy's 403", u, err)
		}
	}
	if status, _ := get(t, c, "GET", "http://api.stripe.com/x", ""); status != 403 {
		t.Errorf("plain http to a routed TLS host: %d", status)
	}
	want := "a.b.s3.us-east-1.amazonaws.com:443 api.stripe.com:80 api.stripe.com:8443 api.twilio.com:443 s3.amazonaws.com:443"
	if got := strings.Join(p.Hosts(), " "); got != want {
		t.Errorf("blocked %q, want %q", got, want)
	}
}

func TestNoTrustVariablesWithoutTLS(t *testing.T) {
	p, _, _ := start(t)
	p.Route("doppel-fake-probe:80", "127.0.0.1:1")
	for _, k := range TrustVars {
		if _, ok := p.Env()[k]; ok {
			t.Errorf("%s is set", k)
		}
	}
}
