package certs

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	clock = time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	now   = time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
)

func root(t *testing.T, names ...string) *Root {
	t.Helper()
	a, err := Load(filepath.Join(t.TempDir(), "tls"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := a.Root(names, clock, now)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func pool(r *Root) *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(r.Certificate())
	return p
}

func TestLoadMakesTheKeyOnceOwnerOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "store", "tls")
	var wg sync.WaitGroup
	keys := make([]*Authority, 8)
	errs := make([]error, 8)
	for i := range keys {
		wg.Add(1)
		go func() {
			defer wg.Done()
			keys[i], errs[i] = Load(dir)
		}()
	}
	wg.Wait()
	for i := range keys {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
	}
	again, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !again.key.Equal(keys[0].key) {
		t.Fatal("a second Load made a new key")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != KeyFile {
		t.Fatalf("the directory holds %v, want only %s", entries, KeyFile)
	}
	if runtime.GOOS != "windows" {
		for path, want := range map[string]os.FileMode{dir: 0o700, filepath.Join(dir, KeyFile): 0o600} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != want {
				t.Errorf("%s has mode %v, want %v", path, info.Mode().Perm(), want)
			}
		}
	}
}

func TestLoadRefusesAnotherFile(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, KeyFile), []byte("not a key"), 0o600)
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "remove it") {
		t.Fatalf("Load = %v, want an error saying to remove the file", err)
	}
}

func TestRootIsConstrained(t *testing.T) {
	r := root(t, "api.stripe.com", "*.s3.*.amazonaws.com", "doppel-fake-fcm")
	c := r.Certificate()
	if !c.IsCA || !c.MaxPathLenZero || c.MaxPathLen != 0 {
		t.Errorf("IsCA %v, MaxPathLen %d (zero %v); want a CA with path length 0", c.IsCA, c.MaxPathLen, c.MaxPathLenZero)
	}
	if c.KeyUsage != x509.KeyUsageCertSign {
		t.Errorf("key usage %v, want only certificate signing", c.KeyUsage)
	}
	if !slices.Equal(c.ExtKeyUsage, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}) {
		t.Errorf("extended key usage %v, want server authentication only", c.ExtKeyUsage)
	}
	if want := []string{"amazonaws.com", "api.stripe.com", "doppel-fake-fcm"}; !slices.Equal(c.PermittedDNSDomains, want) || !c.PermittedDNSDomainsCritical {
		t.Errorf("permitted %v (critical %v), want %v, critical", c.PermittedDNSDomains, c.PermittedDNSDomainsCritical, want)
	}
	if len(c.ExcludedIPRanges) != 2 {
		t.Errorf("excluded IP ranges %v, want every IPv4 and IPv6 address", c.ExcludedIPRanges)
	}
	nb, na := Window(clock, now)
	if !c.NotBefore.Equal(nb) || !c.NotAfter.Equal(na) {
		t.Errorf("valid %v to %v, want %v to %v", c.NotBefore, c.NotAfter, nb, na)
	}
}

func TestWindowCoversTheClockAndNow(t *testing.T) {
	for _, tc := range []struct{ clock, now time.Time }{{clock, now}, {now, clock}, {clock, clock}} {
		nb, na := Window(tc.clock, tc.now)
		for _, at := range []time.Time{tc.clock, tc.now, tc.now.Add(6 * 24 * time.Hour)} {
			if at.Before(nb) || at.After(na) {
				t.Errorf("Window(%v, %v) = %v..%v misses %v", tc.clock, tc.now, nb, na, at)
			}
		}
		if lo := min(tc.clock.Unix(), tc.now.Unix()); nb.Unix() < lo-int64(2*Before/time.Second) {
			t.Errorf("Window starts at %v, long before %v", nb, lo)
		}
	}
}

func verify(r *Root, leaf *x509.Certificate, host string, at time.Time) error {
	_, err := leaf.Verify(x509.VerifyOptions{DNSName: host, Roots: pool(r), CurrentTime: at, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	return err
}

func TestLeavesVerify(t *testing.T) {
	names := []string{"api.stripe.com", "*.s3.*.amazonaws.com", "doppel-fake-fcm"}
	r := root(t, names...)
	cfg := r.Config(names)
	for _, host := range []string{"api.stripe.com", "invoices.s3.us-east-1.amazonaws.com", "doppel-fake-fcm"} {
		c, err := cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: host})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(c.Leaf.DNSNames, []string{host}) {
			t.Errorf("%s: leaf names %v", host, c.Leaf.DNSNames)
		}
		for _, at := range []time.Time{clock, now} {
			if err := verify(r, c.Leaf, host, at); err != nil {
				t.Errorf("%s at %v: %v", host, at, err)
			}
		}
		if err := verify(r, c.Leaf, host, clock.Add(-2*Before)); err == nil {
			t.Errorf("%s verifies before its window", host)
		}
		if err := verify(r, c.Leaf, host, now.Add(After+time.Hour)); err == nil {
			t.Errorf("%s verifies after its window", host)
		}
	}
	c, err := cfg.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.Leaf.DNSNames, []string{"api.stripe.com", "doppel-fake-fcm"}) {
		t.Errorf("leaf without SNI names %v", c.Leaf.DNSNames)
	}
	c, _ = cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: "example.com"})
	if err := verify(r, c.Leaf, "example.com", clock); err == nil {
		t.Error("a leaf verified for a name the listener doesn't serve")
	}
	again, _ := cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: "api.stripe.com"})
	first, _ := cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: "api.stripe.com"})
	if again != first {
		t.Error("a second handshake issued a new certificate")
	}
}

func sign(t *testing.T, r *Root, tmpl *x509.Certificate) *x509.Certificate {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl.SerialNumber = serial()
	tmpl.NotBefore, tmpl.NotAfter = r.notBefore, r.notAfter
	der, err := x509.CreateCertificate(rand.Reader, tmpl, r.cert, &key.PublicKey, r.a.key)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestConstraintsHold(t *testing.T) {
	r := root(t, "api.stripe.com")
	for name, tmpl := range map[string]*x509.Certificate{
		"another host":  {DNSNames: []string{"www.example.com"}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}},
		"parent domain": {DNSNames: []string{"stripe.com"}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}},
		"an IP address": {IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}},
	} {
		leaf := sign(t, r, tmpl)
		host := "www.example.com"
		if len(tmpl.DNSNames) > 0 {
			host = tmpl.DNSNames[0]
		} else {
			host = "127.0.0.1"
		}
		if err := verify(r, leaf, host, clock); err == nil {
			t.Errorf("%s: verified", name)
		}
	}
	interKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	interTmpl := &x509.Certificate{SerialNumber: serial(), Subject: pkix.Name{CommonName: "inter"}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign, NotBefore: r.notBefore, NotAfter: r.notAfter}
	interDER, err := x509.CreateCertificate(rand.Reader, interTmpl, r.cert, &interKey.PublicKey, r.a.key)
	if err != nil {
		t.Fatal(err)
	}
	inter, _ := x509.ParseCertificate(interDER)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leafDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: serial(), DNSNames: []string{"api.stripe.com"},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, NotBefore: r.notBefore, NotAfter: r.notAfter}, inter, &leafKey.PublicKey, interKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(leafDER)
	inters := x509.NewCertPool()
	inters.AddCert(inter)
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: "api.stripe.com", Roots: pool(r), Intermediates: inters, CurrentTime: clock}); err == nil {
		t.Error("a leaf under a CA under the root verified")
	}

	if err := verify(r, sign(t, r, &x509.Certificate{DNSNames: []string{"x.api.stripe.com"}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}), "x.api.stripe.com", clock); err != nil {
		t.Errorf("a subdomain: %v", err)
	}
}

func TestMatchValidConstraints(t *testing.T) {
	for _, tc := range []struct {
		name, host string
		want       bool
	}{
		{"api.stripe.com", "api.stripe.com", true},
		{"api.stripe.com", "x.api.stripe.com", false},
		{"*.s3.amazonaws.com", "invoices.s3.amazonaws.com", true},
		{"*.s3.amazonaws.com", "a.b.s3.amazonaws.com", false},
		{"*.s3.amazonaws.com", "s3.amazonaws.com", false},
		{"*.s3.*.amazonaws.com", "invoices.s3.eu-west-1.amazonaws.com", true},
		{"s3.*.amazonaws.com", "s3.eu-west-1.amazonaws.com", true},
		{"s3.*.amazonaws.com", "s3..amazonaws.com", false},
	} {
		if got := Match(tc.name, tc.host); got != tc.want {
			t.Errorf("Match(%q, %q) = %v", tc.name, tc.host, got)
		}
	}
	for name, ok := range map[string]bool{
		"api.stripe.com": true, "doppel-fake-fcm": true, "*.s3.*.amazonaws.com": true,
		"API.stripe.com": false, "*.com": false, "a.*": false, "x*.example.com": false, "a..b": false,
		"-a.example.com": false, "api.stripe.com.": false, "": false,
	} {
		if err := Valid(name); (err == nil) != ok {
			t.Errorf("Valid(%q) = %v", name, err)
		}
	}
	got := Constraints([]string{"s3.amazonaws.com", "*.s3.*.amazonaws.com", "email.*.amazonaws.com", "api.twilio.com", "verify.twilio.com", "api.twilio.com"})
	if want := []string{"amazonaws.com", "api.twilio.com", "verify.twilio.com"}; !slices.Equal(got, want) {
		t.Errorf("Constraints = %v, want %v", got, want)
	}
}

func TestServesHTTP2AndHTTP1(t *testing.T) {
	names := []string{"fcm.googleapis.com"}
	r := root(t, names...)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{TLSConfig: r.Config(names), Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		io.WriteString(w, req.Proto+" "+req.Host)
	})}
	go srv.ServeTLS(l, "", "")
	defer srv.Close()
	for _, h2 := range []bool{true, false} {
		tr := &http.Transport{
			TLSClientConfig:   &tls.Config{RootCAs: pool(r), Time: func() time.Time { return clock }},
			ForceAttemptHTTP2: h2,
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return net.Dial(network, l.Addr().String())
			},
		}
		if !h2 {
			tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
		}
		resp, err := (&http.Client{Transport: tr}).Get("https://fcm.googleapis.com/v1")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		want := "HTTP/1.1 fcm.googleapis.com"
		if h2 {
			want = "HTTP/2.0 fcm.googleapis.com"
		}
		if string(b) != want {
			t.Errorf("got %q, want %q", b, want)
		}
		tr.CloseIdleConnections()
	}
}

func TestSteppingRootFollowsTheClock(t *testing.T) {
	a, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := clock
	r, err := a.SteppingRoot([]string{"api.stripe.com"}, func() time.Time { return at }, now)
	if err != nil {
		t.Fatal(err)
	}
	if want := now.Add(After + Horizon).Truncate(time.Second); !r.cert.NotAfter.Equal(want) {
		t.Errorf("root valid to %v, want %v", r.cert.NotAfter, want)
	}
	cfg := r.Config([]string{"api.stripe.com"})
	get := func() *x509.Certificate {
		t.Helper()
		c, err := cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: "api.stripe.com"})
		if err != nil {
			t.Fatal(err)
		}
		return c.Leaf
	}
	first := get()
	for _, when := range []time.Time{clock, now} {
		if err := verify(r, first, "api.stripe.com", when); err != nil {
			t.Errorf("at %v: %v", when, err)
		}
	}
	at = clock.Add(time.Hour)
	if get() != first {
		t.Error("a leaf with days left was issued again")
	}
	for _, ahead := range []time.Duration{30 * 24 * time.Hour, 3 * 365 * 24 * time.Hour, 9 * 365 * 24 * time.Hour} {
		at = now.Add(ahead)
		leaf := get()
		if err := verify(r, leaf, "api.stripe.com", at); err != nil {
			t.Errorf("clock %v ahead: %v", ahead, err)
		}
		if err := verify(r, leaf, "api.stripe.com", clock); err != nil {
			t.Errorf("clock %v ahead, a process still at the start: %v", ahead, err)
		}
		if err := verify(r, first, "api.stripe.com", at); err == nil {
			t.Errorf("the first leaf still verifies %v ahead; it should have been replaced", ahead)
		}
		if leaf.NotAfter.Sub(at) > After+time.Second {
			t.Errorf("leaf valid to %v, more than a week past the clock %v", leaf.NotAfter, at)
		}
	}
	f := root(t, "api.stripe.com")
	fc := f.Config([]string{"api.stripe.com"})
	x, _ := fc.GetCertificate(&tls.ClientHelloInfo{ServerName: "api.stripe.com"})
	y, _ := fc.GetCertificate(&tls.ClientHelloInfo{ServerName: "api.stripe.com"})
	if x != y || !x.Leaf.NotAfter.Equal(f.cert.NotAfter) {
		t.Error("a fixed run's leaf changed")
	}
}
