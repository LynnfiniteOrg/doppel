package shim

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/certs"
	"github.com/LynnfiniteOrg/doppel/internal/outbound"
)

const tlsScript = `
const https = require("node:https");
const tls = require("node:tls");
const http2 = require("node:http2");
const http = require("node:http");
const body = (res) => new Promise((resolve) => { let b = ""; res.on("data", (d) => (b += d)); res.on("end", () => resolve(b)); });
const get = (url, opts = {}) => new Promise((resolve) => {
  https.get(url, opts, (res) => body(res).then(resolve)).on("error", (e) => resolve(e.code));
});
const raw = (connect) => new Promise((resolve) => {
  const s = connect();
  let data = "";
  s.on("secureConnect", () => s.write("GET /raw HTTP/1.1\r\nHost: api.stripe.com\r\nConnection: close\r\n\r\n"));
  s.on("data", (d) => (data += d));
  s.on("end", () => resolve(data.slice(data.indexOf("\r\n\r\n") + 4)));
  s.on("error", (e) => resolve(e.code));
});
const h2 = (origin, path, extra = {}) => new Promise((resolve) => {
  const session = http2.connect(origin);
  session.on("error", (e) => resolve(e.code));
  const req = session.request({ ":path": path, ":method": "POST", ...extra });
  let b = "";
  req.on("data", (d) => (b += d));
  req.on("end", () => { session.close(); resolve(b); });
  req.on("error", (e) => resolve(e.code));
  req.end("h2");
});
// https through the proxy, as clients that honor HTTPS_PROXY tunnel: CONNECT, then TLS inside.
const viaProxy = (host, path) => new Promise((resolve) => {
  const proxy = new URL(process.env.HTTPS_PROXY);
  http.request({ host: proxy.hostname, port: proxy.port, method: "CONNECT", path: host + ":443" }).on("connect", (res, socket) => {
    if (res.statusCode !== 200) return resolve("status " + res.statusCode);
    https.get({ host, path, socket, agent: false, servername: host }, (r) => body(r).then(resolve)).on("error", (e) => resolve(e.code));
  }).on("error", (e) => resolve(e.code)).end();
});
const out = {};
(async () => {
  out.https = await get("https://api.stripe.com/v1/https");
  out.upper = await get("https://API.STRIPE.COM./v1/upper");
  out.fetch = await (await fetch("https://api.stripe.com/v1/fetch", { method: "POST", body: "hi" })).text();
  out.tls = await raw(() => tls.connect({ host: "api.stripe.com", port: 443, servername: "api.stripe.com" }));
  out.tlsNoSNI = await raw(() => tls.connect({ host: "api.stripe.com", port: 443 }));
  out.tlsPositional = await raw(() => tls.connect(443, "api.stripe.com"));
  out.http2 = await h2("https://api.stripe.com", "/v1/h2");
  out.http2Bucket = await h2("https://invoices.s3.us-east-1.amazonaws.com", "/key");
  // firebase-admin's spelling of the scheme.
  out.http2Scheme = await h2("https://api.stripe.com", "/v1/scheme", { ":scheme": "https:" });
  out.bucket = await get("https://invoices.s3.eu-west-1.amazonaws.com/b.pdf");
  out.stable = await get("https://doppel-fake-probe/stable");
  out.proxy = await viaProxy("api.stripe.com", "/v1/proxy");
  out.untrusted = await get("https://api.stripe.com/v1/x", { ca: [] , agent: false});
  out.other = await get("https://api.twilio.com/x");
  out.otherBucketDepth = await get("https://a.b.s3.us-east-1.amazonaws.com/x");
  try { await fetch("https://api.openai.com/v1/x"); out.otherFetch = "connected"; } catch (e) { out.otherFetch = e.cause?.code; }
  console.log(JSON.stringify(out));
})();
`

func tlsFake(t *testing.T, a *certs.Authority, mark string, names ...string) (string, []byte) {
	t.Helper()
	root, err := a.Root(names, time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{TLSConfig: root.Config(names), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		fmt.Fprintf(w, "%s %s %s %s", mark, r.Proto, r.Host, r.URL.Path)
	})}
	go srv.ServeTLS(l, "", "")
	t.Cleanup(func() { srv.Close() })
	return l.Addr().String(), root.PEM()
}

func runTLS(t *testing.T, dir string, p *outbound.Proxy) map[string]string {
	t.Helper()
	opts, err := NodeOptions(dir)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "-e", tlsScript)
	cmd.Env = append(os.Environ(), "NODE_OPTIONS="+opts)
	for k, v := range p.Env() {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var got map[string]string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("bad output: %s", out)
	}
	return got
}

func tlsRun(t *testing.T, a *certs.Authority, mark string) *outbound.Proxy {
	t.Helper()
	p, _ := startProxy(t)
	names := []string{"api.stripe.com", "*.s3.*.amazonaws.com", "doppel-fake-probe"}
	addr, pem := tlsFake(t, a, mark, names...)
	for _, n := range names {
		p.Route(n+":443", addr)
	}
	file := filepath.Join(t.TempDir(), "doppel-ca.pem")
	if err := os.WriteFile(file, pem, 0o644); err != nil {
		t.Fatal(err)
	}
	p.Trust(file)
	return p
}

func TestNodeShimRoutesRealHostsOverTLS(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	a, err := certs.Load(filepath.Join(t.TempDir(), "tls"))
	if err != nil {
		t.Fatal(err)
	}
	p := tlsRun(t, a, "fake")
	got := runTLS(t, t.TempDir(), p)
	fetchProto := "fake HTTP/1.1"
	if strings.HasPrefix(got["fetch"], "fake HTTP/2.0 ") {
		fetchProto = "fake HTTP/2.0"
	}
	want := map[string]string{
		"https":            "fake HTTP/1.1 api.stripe.com /v1/https",
		"upper":            "fake HTTP/1.1 api.stripe.com. /v1/upper",
		"fetch":            fetchProto + " api.stripe.com /v1/fetch",
		"tls":              "fake HTTP/1.1 api.stripe.com /raw",
		"tlsNoSNI":         "fake HTTP/1.1 api.stripe.com /raw",
		"tlsPositional":    "fake HTTP/1.1 api.stripe.com /raw",
		"http2":            "fake HTTP/2.0 api.stripe.com:443 /v1/h2",
		"http2Bucket":      "fake HTTP/2.0 invoices.s3.us-east-1.amazonaws.com:443 /key",
		"http2Scheme":      "fake HTTP/2.0 api.stripe.com:443 /v1/scheme",
		"bucket":           "fake HTTP/1.1 invoices.s3.eu-west-1.amazonaws.com /b.pdf",
		"stable":           "fake HTTP/1.1 doppel-fake-probe /stable",
		"proxy":            "fake HTTP/1.1 api.stripe.com /v1/proxy",
		"untrusted":        "UNABLE_TO_VERIFY_LEAF_SIGNATURE",
		"other":            "ECONNREFUSED",
		"otherBucketDepth": "ECONNREFUSED",
		"otherFetch":       "ECONNREFUSED",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if hosts := strings.Join(p.Hosts(), " "); hosts != "a.b.s3.us-east-1.amazonaws.com:443 api.openai.com:443 api.twilio.com:443" {
		t.Errorf("blocked hosts %q", hosts)
	}
}

func TestNodeShimRoutesRealHostsToEachRunsOwnFake(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	a, err := certs.Load(filepath.Join(t.TempDir(), "tls"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := NodeOptions(dir); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	got := make([]map[string]string, 2)
	for i, mark := range []string{"run-a", "run-b"} {
		p := tlsRun(t, a, mark)
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i] = runTLS(t, dir, p)
		}()
	}
	wg.Wait()
	for i, mark := range []string{"run-a", "run-b"} {
		for _, k := range []string{"https", "fetch", "http2", "bucket", "proxy"} {
			if !strings.HasPrefix(got[i][k], mark+" ") {
				t.Errorf("run %s: %s reached %q", mark, k, got[i][k])
			}
		}
	}
}
