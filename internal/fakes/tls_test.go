package fakes

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/certs"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/outbound"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/probefake"
)

type hostConfig struct {
	fake.Routing
}

func (*hostConfig) Check([]string) error { return nil }

func hostKind(name string, hosts ...string) fake.Kind {
	return fake.Kind{
		Name:   name,
		Config: func() fake.Config { return &hostConfig{} },
		Vars:   func(fake.Config) []string { return []string{"DOPPEL_FAKE_" + strings.ToUpper(name) + "_URL"} },
		Hosts:  func(fake.Config) []string { return hosts },
		Start: func(_ fake.Config, h *fake.Host) (fake.Instance, error) {
			url, err := h.Serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				h.Recorder.Add(record.Call{Service: name, Kind: record.Request, Method: r.Method, Path: r.URL.Path, Request: record.Body(r.Header.Get("Content-Type"), body), Status: 200})
				fmt.Fprintf(w, "%s %s %s tls=%v", r.Proto, fake.RequestHost(r), r.URL.Path, r.TLS != nil)
			}))
			if err != nil {
				return nil, err
			}
			return instance{"DOPPEL_FAKE_" + strings.ToUpper(name) + "_URL": url}, nil
		},
	}
}

type instance map[string]string

func (i instance) Env() map[string]string { return i }
func (instance) Close() error             { return nil }

func register(t *testing.T, ks ...fake.Kind) {
	t.Helper()
	for _, k := range ks {
		remove, err := Register(k)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(remove)
	}
}

type tlsRun struct {
	set   *Set
	out   *outbound.Proxy
	rec   *record.Recorder
	calls string
	pem   []byte
	store string
}

func startTLS(t *testing.T, c Configs) *tlsRun {
	t.Helper()
	if err := c.Check(); err != nil {
		t.Fatal(err)
	}
	r := &tlsRun{store: t.TempDir(), calls: filepath.Join(t.TempDir(), "calls.jsonl")}
	var err error
	if r.rec, err = record.Create(r.calls); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.rec.Close() })
	clock := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	if r.set, err = Start(c, filepath.Join(t.TempDir(), "fakes"), func() time.Time { return clock }, r.rec, record.NewActivity(), record.NewGate(), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.set.Close() })
	if r.pem, err = r.set.ServeTLS(func() (*certs.Authority, error) { return certs.Load(filepath.Join(r.store, "tls")) }, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, a := range r.set.Addresses() {
		r.rec.Normalize(a[0], a[1])
	}
	if r.out, err = outbound.Start(r.rec); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.out.Close() })
	for _, route := range r.set.Routes() {
		r.out.Route(route[0], route[1])
	}
	return r
}

func (r *tlsRun) client(t *testing.T, h2 bool) *http.Client {
	t.Helper()
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(r.pem) {
		t.Fatal("no root certificate")
	}
	proxy, _ := url.Parse(r.out.Env()["HTTPS_PROXY"])
	tr := &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: &tls.Config{RootCAs: roots}, ForceAttemptHTTP2: h2}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

func get(t *testing.T, c *http.Client, u string) (string, error) {
	t.Helper()
	resp, err := c.Post(u, "application/json", strings.NewReader(`{"amount":1200}`))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("%s: %d %s", u, resp.StatusCode, b)
	}
	return string(b), nil
}

func TestRealHostsReachTheFake(t *testing.T) {
	register(t, hostKind("realprobe", "api.real.test", "*.bucket.real.test"))
	r := startTLS(t, Configs{"realprobe": &hostConfig{}})
	routes := map[string]bool{}
	for _, route := range r.set.Routes() {
		routes[route[0]] = true
	}
	if !routes["api.real.test:443"] || !routes["*.bucket.real.test:443"] || len(routes) != 2 {
		t.Fatalf("routes %v", r.set.Routes())
	}
	for _, tc := range []struct {
		url  string
		h2   bool
		want string
	}{
		{"https://api.real.test/v1/charges", false, "HTTP/1.1 api.real.test /v1/charges tls=true"},
		{"https://api.real.test/v1/charges", true, "HTTP/2.0 api.real.test /v1/charges tls=true"},
		{"https://invoices.bucket.real.test/key", false, "HTTP/1.1 invoices.bucket.real.test /key tls=true"},
	} {
		got, err := get(t, r.client(t, tc.h2), tc.url)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("%s (h2 %v): %q, want %q", tc.url, tc.h2, got, tc.want)
		}
	}
	if _, err := get(t, http.DefaultClient, r.set.Env()["DOPPEL_FAKE_REALPROBE_URL"]+"/v1/charges"); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{"https://api.other.test/x", "https://bucket.real.test/x", "https://a.b.bucket.real.test/x"} {
		if _, err := get(t, r.client(t, false), u); err == nil {
			t.Errorf("%s reached something", u)
		}
	}
	if got := strings.Join(r.out.Hosts(), " "); got != "a.b.bucket.real.test:443 api.other.test:443 bucket.real.test:443" {
		t.Errorf("blocked %q", got)
	}
	r.rec.Close()
	calls := serviceCalls(t, r.calls, "realprobe")
	if len(calls) != 4 {
		t.Fatalf("calls %+v", calls)
	}
	for i := range calls {
		calls[i].Seq = 0
	}
	a, _ := json.Marshal(calls[0])
	for _, c := range calls[1:] {
		if c.Path == calls[0].Path {
			b, _ := json.Marshal(c)
			if string(a) != string(b) {
				t.Errorf("recorded differently:\n%s\n%s", a, b)
			}
		}
	}
}

func serviceCalls(t *testing.T, path, service string) []record.Call {
	t.Helper()
	all, err := record.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []record.Call
	for _, c := range all {
		if c.Service == service {
			out = append(out, c)
		}
	}
	return out
}

func TestRealHostsOff(t *testing.T) {
	register(t, hostKind("realprobe", "api.real.test"))
	var c Configs
	if err := json.Unmarshal([]byte(`{"realprobe": {"real_hosts": false}}`), &c); err != nil {
		t.Fatal(err)
	}
	r := startTLS(t, c)
	if len(r.set.Routes()) != 0 || r.pem != nil {
		t.Fatalf("routes %v, root %q", r.set.Routes(), r.pem)
	}
	if _, err := os.Stat(filepath.Join(r.store, "tls")); !os.IsNotExist(err) {
		t.Fatalf("the authority was made: %v", err)
	}
	if _, ok := r.out.Env()["NODE_EXTRA_CA_CERTS"]; ok {
		t.Fatal("the trust variables are set")
	}
	proxy, _ := url.Parse(r.out.Env()["HTTPS_PROXY"])
	if _, err := (&http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy)}}).Get("https://api.real.test/x"); err == nil {
		t.Fatal("reached api.real.test")
	}
	if got := strings.Join(r.out.Hosts(), " "); got != "api.real.test:443" {
		t.Fatalf("blocked %q", got)
	}
	b, _ := json.Marshal(c)
	if string(b) != `{"realprobe":{"real_hosts":false}}` {
		t.Fatalf("marshalled %s", b)
	}
	b, _ = json.Marshal(Configs{"realprobe": &hostConfig{}})
	if string(b) != `{"realprobe":{}}` {
		t.Fatalf("marshalled %s", b)
	}
}

func TestStableNameOverHTTPS(t *testing.T) {
	register(t, probefake.Kind)
	r := startTLS(t, Configs{"probe": &probefake.Config{}})
	req, _ := http.NewRequest("POST", "https://doppel-fake-probe/hooks", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer probe")
	resp, err := r.client(t, false).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var v map[string]any
	json.NewDecoder(resp.Body).Decode(&v)
	if v["host"] != "doppel-fake-probe" {
		t.Fatalf("seen %v", v)
	}
	if len(r.out.Hosts()) != 0 {
		t.Fatalf("blocked %v", r.out.Hosts())
	}
}

func TestRealHostsConflict(t *testing.T) {
	register(t, hostKind("realprobe", "api.real.test"), hostKind("otherprobe", "*.real.test"))
	err := Configs{"realprobe": &hostConfig{}, "otherprobe": &hostConfig{}}.Check()
	if err == nil || !strings.Contains(err.Error(), `both stand for`) || !strings.Contains(err.Error(), `"real_hosts": false`) {
		t.Fatalf("Check = %v", err)
	}
	off := false
	if err := (Configs{"realprobe": &hostConfig{}, "otherprobe": &hostConfig{fake.Routing{RealHosts: &off}}}).Check(); err != nil {
		t.Fatalf("with one off: %v", err)
	}
	if err := (Configs{"realprobe": &hostConfig{}}).Check(); err != nil {
		t.Fatal(err)
	}
}

func TestHostsNeedRouting(t *testing.T) {
	k := hostKind("realprobe", "api.real.test")
	k.Config = func() fake.Config { return &probefake.Config{} }
	if _, err := Register(k); err == nil || !strings.Contains(err.Error(), "fake.Routing") {
		t.Fatalf("Register = %v", err)
	}
	register(t, hostKind("realprobe", "API.real.test"))
	if err := (Configs{"realprobe": &hostConfig{}}).Check(); err == nil || !strings.Contains(err.Error(), "lowercase") {
		t.Fatalf("Check = %v", err)
	}
}

func TestBuiltInHosts(t *testing.T) {
	allEmpty := map[string]map[string]any{}
	for _, name := range Names() {
		allEmpty[name] = map[string]any{}
	}
	raw, err := json.Marshal(allEmpty)
	if err != nil {
		t.Fatal(err)
	}
	var c Configs
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	if err := c.Check(); err != nil {
		t.Fatal(err)
	}
	hosts := RealHosts(c)
	for name, want := range map[string]string{
		"stripe":  "api.stripe.com connect.stripe.com",
		"mail":    "api.resend.com",
		"sms":     "api.twilio.com verify.twilio.com",
		"fcm":     "fcm.googleapis.com iid.googleapis.com oauth2.googleapis.com",
		"upstash": "*.upstash.io",
		"paddle":  "api.paddle.com sandbox-api.paddle.com",
		"paypal":  "api-m.paypal.com api-m.sandbox.paypal.com api.paypal.com api.sandbox.paypal.com",
		"gcal":    "www.googleapis.com calendar.googleapis.com accounts.google.com oauth2.googleapis.com openidconnect.googleapis.com",
	} {
		if got := strings.Join(hosts[name], " "); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	for _, name := range []string{"http", "webpush", "webhooks", "oidc"} {
		if len(hosts[name]) != 0 {
			t.Errorf("%s stands for %v", name, hosts[name])
		}
	}
	c = Configs{}
	json.Unmarshal([]byte(`{"mail":{"provider":"smtp"}}`), &c)
	c.Check()
	if len(RealHosts(c)) != 0 {
		t.Errorf("SMTP stands for %v", RealHosts(c))
	}
}

func TestUntrustedClientWarns(t *testing.T) {
	register(t, hostKind("realprobe", "api.real.test"))
	r := startTLS(t, Configs{"realprobe": &hostConfig{}})
	proxy, _ := url.Parse(r.out.Env()["HTTPS_PROXY"])
	untrusted := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: &tls.Config{RootCAs: x509.NewCertPool()}}}
	if _, err := untrusted.Get("https://api.real.test/x"); err == nil {
		t.Fatal("a client that doesn't trust the root connected")
	}
	var warnings []string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if warnings = r.rec.Warnings(); len(warnings) > 0 {
			break
		}
	}
	if len(warnings) != 1 || !strings.HasPrefix(warnings[0], "TLS to doppel-fake-realprobe: a TLS handshake failed (remote error: tls: bad certificate)") || strings.Contains(warnings[0], "127.0.0.1") {
		t.Fatalf("warnings %q", warnings)
	}
	if r.rec.Counts()["realprobe"] != 0 || len(r.out.Hosts()) != 0 {
		t.Fatalf("counts %v, blocked %v", r.rec.Counts(), r.out.Hosts())
	}
}
