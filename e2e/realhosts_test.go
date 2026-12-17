package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

const goTLSClient = `package main

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
)

func main() {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		pem, err := os.ReadFile(os.Getenv("SSL_CERT_FILE"))
		if err != nil {
			panic(err)
		}
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM(pem)
		tr.TLSClientConfig = &tls.Config{RootCAs: roots}
	}
	req, err := http.NewRequest("POST", os.Args[1], strings.NewReader(os.Args[2]))
	if err != nil {
		panic(err)
	}
	req.Header.Set("Authorization", "Bearer sk_test_doppel")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	fmt.Printf("%d %s\n%s", resp.StatusCode, resp.Proto, b)
	if resp.StatusCode != 200 {
		os.Exit(1)
	}
}
`

func buildGoTLSClient(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		return ""
	}
	src := t.TempDir()
	for name, data := range map[string]string{"main.go": goTLSClient, "go.mod": "module client\n\ngo 1.24\n"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(t.TempDir(), "client")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.Command(goBin, "build", "-o", out, ".")
	cmd.Dir = src
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=-mod=mod")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build the Go client: %v: %s", err, b)
	}
	return out
}

func (e *env) runJSON(args ...string) (runOut, int, string) {
	out, code := e.doppel(args...)
	var r runOut
	json.Unmarshal(out, &r)
	return r, code, string(out)
}

func TestRealHostsOfficialSDKs(t *testing.T) {
	t.Parallel()
	goClient := buildGoTLSClient(t)
	b := backend{"sqlite", "doppel.realhosts.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "realhosts", "", "", ""), store: filepath.Join(t.TempDir(), "store"), extras: []string{"GO_CLIENT=" + goClient}}
	snap := e.snapshot("base")
	if seeded := serviceCalls(t, filepath.Join(snap.Path, "logs", "calls.jsonl"), "stripe"); len(seeded) != 2 {
		t.Fatalf("the seed's Stripe calls: %+v", seeded)
	}

	forks := []string{e.fork("base", "a").Name, e.fork("base", "b").Name}
	runs := make([]runOut, 2)
	outs := make([]string, 2)
	codes := make([]int, 2)
	var wg sync.WaitGroup
	for i, f := range forks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runs[i], codes[i], outs[i] = e.runJSON("run", f)
		}()
	}
	wg.Wait()
	want := map[string]string{
		"stripe": "POST /v1/customers 200\nPOST /v1/payment_intents 200\nPOST /v1/customers 200\nPOST /v1/payment_intents 200",
		"mail":   "POST /emails 200\nPOST /emails 200",
		"sms": "POST /2010-04-01/Accounts/AC00000000000000000000000000000001/Messages.json 201\n" +
			"POST /v2/Services/VA0123456789abcdef0123456789abcdef/Verifications 201\n" +
			"POST /2010-04-01/Accounts/AC00000000000000000000000000000001/Messages.json 201\n" +
			"POST /v2/Services/VA0123456789abcdef0123456789abcdef/Verifications 201",
		"s3": "PUT /invoices/orders/2.txt 200\nGET /invoices/orders/2.txt 200\nPUT /invoices/orders/3.txt 200\nGET /invoices/orders/3.txt 200\nGET /invoices 200",
	}
	for i, r := range runs {
		if codes[i] != 0 || !r.OK {
			t.Fatalf("run %s (exit %d): %s", forks[i], codes[i], outs[i])
		}
		if len(r.Blocked) != 0 || r.Calls["blocked"] != 0 {
			t.Fatalf("run %s blocked %v", r.Fork, r.Blocked)
		}
		for service, w := range want {
			if got := strings.Join(serviceTrace(t, r, service), "\n"); got != w {
				t.Errorf("run %s %s calls:\n%s\nwant\n%s", r.Fork, service, got, w)
			}
		}
		if !strings.Contains(r.Output, `"customer":"cus_doppel00000000000002"`) || !strings.Contains(r.Output, `"customer":"cus_doppel00000000000003"`) || strings.Contains(r.Output, "00000000000004") {
			t.Errorf("run %s output: %s", r.Fork, r.Output)
		}
		if !strings.Contains(r.Output, `["orders/1.txt","orders/2.txt","orders/3.txt"]`) {
			t.Errorf("run %s invoices: %s", r.Fork, r.Output)
		}
		for _, w := range r.Warnings {
			if strings.Contains(w, "TLS") {
				t.Errorf("run %s warns %q", r.Fork, w)
			}
		}
	}
	if d := e.diff(forks[0], forks[1]); !d.Equal {
		t.Fatalf("the same code on two forks differs: %+v", d)
	}

	changed := fixtureApp(t, "realhosts", "shop/server.mjs", `const AMOUNT = 1200;`, `const AMOUNT = 1500;`)
	c := e.run(e.fork("base", "c").Name, changed)
	d := e.diff(forks[0], c.Fork)
	if d.Equal || len(d.Calls) == 0 || len(d.Emails) == 0 || len(d.Database) == 0 || len(d.Files) == 0 {
		t.Fatalf("the planted change: calls %v, emails %v, database %v, files %v", d.Calls, d.Emails, d.Database, d.Files)
	}
	if calls, _ := json.Marshal(d.Calls); !strings.Contains(string(calls), "/v1/payment_intents") || !strings.Contains(string(calls), "1500") {
		t.Errorf("the changed amount isn't in the calls: %s", calls)
	}

	if goClient == "" {
		t.Log("go is not installed: skipping the Go client")
	} else {
		r, code, out := e.runJSON("run", e.fork("base", "go").Name, "--scenario", "go")
		if code != 0 || !r.OK || len(r.Blocked) != 0 {
			t.Fatalf("the Go client (exit %d): %s", code, out)
		}
		if !strings.HasPrefix(r.Output, "200 HTTP/2.0\n") || !strings.Contains(strings.ReplaceAll(r.Output, " ", ""), `"id":"cus_doppel00000000000002"`) {
			t.Errorf("the Go client got %s", r.Output)
		}
		if got := serviceTrace(t, r, "stripe"); !slices.Equal(got, []string{"POST /v1/customers 200"}) {
			t.Errorf("the Go client's Stripe calls: %v", got)
		}
	}

	off := fixtureApp(t, "realhosts", "doppel.realhosts.json", `"stripe": {}`, `"stripe": {"real_hosts": false}`)
	r, code, out := e.runJSON("run", e.fork("base", "off").Name, "--code", off)
	if code == 0 || r.OK {
		t.Fatalf("with real_hosts false the scenario passed: %s", out)
	}
	if !slices.Equal(r.Blocked, []string{"api.stripe.com:443"}) || len(serviceTrace(t, r, "stripe")) != 0 {
		t.Fatalf("with real_hosts false: blocked %v, stripe %v", r.Blocked, serviceTrace(t, r, "stripe"))
	}
}
