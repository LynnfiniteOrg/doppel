package shim

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/outbound"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const routeScript = `
const http = require("node:http");
const https = require("node:https");
const net = require("node:net");
const raw = (connect) => new Promise((resolve) => {
  const s = connect();
  let data = "";
  s.on("connect", () => s.write("GET /raw HTTP/1.1\r\nHost: doppel-fake-probe\r\nConnection: close\r\n\r\n"));
  s.on("data", (d) => (data += d));
  s.on("end", () => resolve(data.slice(data.indexOf("\r\n\r\n") + 4)));
  s.on("error", (e) => resolve(e.code));
});
const get = (mod, url) => new Promise((resolve) => {
  mod.get(url, (res) => { let b = ""; res.on("data", (d) => (b += d)); res.on("end", () => resolve(b)); }).on("error", (e) => resolve(e.code));
});
const out = {};
(async () => {
  out.fetch = await (await fetch("http://doppel-fake-probe/hooks?x=1", { method: "POST", body: "hi" })).text();
  out.upper = await (await fetch("http://DOPPEL-FAKE-PROBE./up")).text();
  out.port80 = await (await fetch("http://doppel-fake-probe:80/p80")).text();
  out.http = await get(http, "http://doppel-fake-probe/http");
  out.httpOptions = await new Promise((resolve) => {
    http.request({ host: "doppel-fake-probe", port: 80, path: "/opts", method: "PUT" }, (res) => {
      let b = ""; res.on("data", (d) => (b += d)); res.on("end", () => resolve(b));
    }).on("error", (e) => resolve(e.code)).end();
  });
  out.net = await raw(() => net.connect(80, "doppel-fake-probe"));
  out.netOptions = await raw(() => net.connect({ host: "doppel-fake-probe", port: 80 }));
  if (process.env.ONLY_ROUTED) return console.log(JSON.stringify(out));
  try { await fetch("http://doppel-fake-probe:8080/other"); out.otherPort = "connected"; }
  catch (e) { out.otherPort = e.cause?.code; }
  out.https = await get(https, "https://doppel-fake-probe/secure");
  try { await fetch("http://doppel-fake-other/x"); out.otherFake = "connected"; }
  catch (e) { out.otherFake = e.cause?.code; }
  console.log(JSON.stringify(out));
})();
`

func probe(t *testing.T, mark string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s %s %s %s", mark, r.Method, r.Host, r.URL.RequestURI())
	}))
	t.Cleanup(srv.Close)
	return srv
}

func runRoutes(t *testing.T, dir string, p *outbound.Proxy, extra ...string) map[string]string {
	t.Helper()
	opts, err := NodeOptions(dir)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "-e", routeScript)
	cmd.Env = append(os.Environ(), "NODE_OPTIONS="+opts)
	for k, v := range p.Env() {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Env = append(cmd.Env, extra...)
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

func startProxy(t *testing.T) (*outbound.Proxy, *record.Recorder) {
	t.Helper()
	rec, err := record.Create(filepath.Join(t.TempDir(), "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rec.Close() })
	p, err := outbound.Start(rec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return p, rec
}

func TestNodeShimRoutesStableFakeHosts(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	for _, tc := range []struct{ name, noProxy string }{
		{"default NO_PROXY", ""},
		{"NO_PROXY *", "NO_PROXY=*"},
		{"NO_PROXY names it", "NO_PROXY=" + outbound.NoProxy + ",doppel-fake-probe"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := startProxy(t)
			srv := probe(t, "probe")
			p.Route("doppel-fake-probe:80", strings.TrimPrefix(srv.URL, "http://"))
			var extra []string
			if tc.noProxy != "" {
				extra = append(extra, tc.noProxy, "no_proxy="+strings.TrimPrefix(tc.noProxy, "NO_PROXY="), "ONLY_ROUTED=1")
			}
			got := runRoutes(t, t.TempDir(), p, extra...)
			want := map[string]string{
				"fetch":       "probe POST doppel-fake-probe /hooks?x=1",
				"upper":       "probe GET doppel-fake-probe. /up",
				"port80":      "probe GET doppel-fake-probe /p80",
				"http":        "probe GET doppel-fake-probe /http",
				"httpOptions": "probe PUT doppel-fake-probe /opts",
				"net":         "probe GET doppel-fake-probe /raw",
				"netOptions":  "probe GET doppel-fake-probe /raw",
			}
			if tc.noProxy == "" {
				want["otherPort"], want["https"], want["otherFake"] = "ECONNREFUSED", "ECONNREFUSED", "ECONNREFUSED"
			}
			for k, v := range want {
				if got[k] != v {
					t.Errorf("%s = %q, want %q", k, got[k], v)
				}
			}
			if tc.noProxy == "" {
				if hosts := strings.Join(p.Hosts(), " "); hosts != "doppel-fake-other:80 doppel-fake-probe:443 doppel-fake-probe:8080" {
					t.Errorf("blocked hosts %q", hosts)
				}
			}
		})
	}
}

func TestNodeShimRoutesEachRunToItsOwnFake(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	if _, err := NodeOptions(dir); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	got := make([]map[string]string, 2)
	for i, mark := range []string{"run-a", "run-b"} {
		p, _ := startProxy(t)
		srv := probe(t, mark)
		p.Route("doppel-fake-probe:80", strings.TrimPrefix(srv.URL, "http://"))
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i] = runRoutes(t, dir, p)
		}()
	}
	wg.Wait()
	for i, mark := range []string{"run-a", "run-b"} {
		for _, k := range []string{"fetch", "http", "net"} {
			if !strings.HasPrefix(got[i][k], mark+" ") {
				t.Errorf("run %s: %s reached %q", mark, k, got[i][k])
			}
		}
	}
}
