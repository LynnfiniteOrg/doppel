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

func TestConcurrentNodeOptionsInstall(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shared shims")
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			option, err := NodeOptions(dir)
			if err != nil || !strings.HasPrefix(option, "--require=") {
				t.Errorf("install = %q, %v", option, err)
			}
			got, err := os.ReadFile(filepath.Join(dir, "node.cjs"))
			if err != nil || string(got) != string(node) {
				t.Errorf("incomplete shim after install: %v", err)
			}
		})
	}
	wg.Wait()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 || entries[0].Name() != NodeCacheDir || !entries[0].IsDir() || entries[1].Name() != "node.cjs" {
		t.Fatalf("unexpected install files: %v, %v", entries, err)
	}
	cache, err := os.ReadDir(filepath.Join(dir, NodeCacheDir))
	if err != nil || len(cache) > 1 || len(cache) == 1 && cache[0].Name() != nodeCacheStamp {
		t.Fatalf("unexpected cache files: %v, %v", cache, err)
	}
}

const script = `
const http = require("node:http");
const net = require("node:net");
const local = process.env.LOCAL_URL;
const recorded = async () => (await (await fetch(local + "/count")).text());
const lookup = (host, opts, cb) => opts && opts.all ? cb(null, [{ address: "127.0.0.1", family: 4 }]) : cb(null, "127.0.0.1", 4);
const out = {};
(async () => {
  try { await fetch("https://api.example.test/v1/x"); out.fetch = "connected"; }
  catch (e) { out.fetch = e.cause?.code; }
  out.afterFetch = await recorded();
  out.http = await new Promise((resolve) => http.get("http://plain.example.test/y").on("error", (e) => resolve(e.code)));
  out.afterHttp = await recorded();
  out.net = await new Promise((resolve) => net.connect(5432, "db.example.test").on("error", (e) => resolve(e.code)));
  out.afterNet = await recorded();
  out.prefixed = await new Promise((resolve) => {
    const s = net.connect({ host: "127.vendor.test", port: Number(new URL(local).port), lookup });
    s.on("connect", () => { s.destroy(); resolve("connected"); }).on("error", (e) => resolve(e.code));
  });
  out.ipv6 = await new Promise((resolve) => {
    const server = net.createServer((s) => s.end());
    server.on("error", () => resolve("unavailable"));
    server.listen(0, "::1", () => {
      const s = net.connect(server.address().port, "0:0:0:0:0:0:0:1");
      s.on("connect", () => { s.destroy(); server.close(() => resolve("connected")); });
      s.on("error", (e) => server.close(() => resolve(e.code)));
    });
  });
  out.local = await (await fetch(local + "/hello")).text();
  out.localhost = await (await fetch(local.replace("127.0.0.1", "localhost") + "/hello")).text();
  out.noProxy = await new Promise((resolve) => {
    const s = net.connect({ host: "allowed.test", port: Number(new URL(local).port), lookup });
    s.on("connect", () => { s.destroy(); resolve("connected"); }).on("error", (e) => resolve(e.code));
  });
  out.mapped = await (await fetch(local.replace("127.0.0.1", "[::ffff:127.0.0.1]") + "/hello")).text();
  console.log(JSON.stringify(out));
})();
`

func TestNodeShimBlocksOtherHosts(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	rec, err := record.Create(filepath.Join(dir, "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	p, err := outbound.Start(rec)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/count" {
			fmt.Fprint(w, rec.Counts()[outbound.Service])
			return
		}
		fmt.Fprint(w, "hi")
	}))
	defer srv.Close()
	opts, err := NodeOptions(dir)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "-e", script)
	cmd.Env = append(os.Environ(), "NODE_OPTIONS="+opts, "LOCAL_URL="+srv.URL)
	for k, v := range p.Env() {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Env = append(cmd.Env, "NO_PROXY="+outbound.NoProxy+",.allowed.test")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var got map[string]string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("bad output: %s", out)
	}
	want := map[string]string{
		"fetch": "ECONNREFUSED", "afterFetch": "1",
		"http": "ECONNREFUSED", "afterHttp": "2",
		"net": "ECONNREFUSED", "afterNet": "3",
		"mapped": "hi", "prefixed": "ECONNREFUSED", "local": "hi", "localhost": "hi", "noProxy": "ECONNREFUSED",
	}
	if got["ipv6"] != "connected" && got["ipv6"] != "unavailable" {
		t.Errorf("expanded IPv6 loopback = %q", got["ipv6"])
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	hosts := p.Hosts()
	if len(hosts) != 5 || !strings.HasPrefix(hosts[0], "127.vendor.test:") || !strings.HasPrefix(hosts[1], "allowed.test:") ||
		strings.Join(hosts[2:], " ") != "api.example.test:443 db.example.test:5432 plain.example.test:80" {
		t.Errorf("blocked hosts %q", hosts)
	}
}
