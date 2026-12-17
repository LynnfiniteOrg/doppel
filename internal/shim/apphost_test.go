package shim

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const appHostScript = `
const http = require("node:http");
const net = require("node:net");
const out = {};
const get = (url) => new Promise((resolve) => {
  http.get(url, (res) => { let b = ""; res.on("data", (d) => (b += d)); res.on("end", () => resolve(b)); }).on("error", (e) => resolve(e.code));
});
const raw = () => new Promise((resolve) => {
  const s = net.connect(80, "app.doppel.test");
  let data = "";
  s.on("connect", () => s.write("GET /raw HTTP/1.1\r\nHost: app.doppel.test\r\nConnection: close\r\n\r\n"));
  s.on("data", (d) => (data += d));
  s.on("end", () => resolve(data.slice(data.indexOf("\r\n\r\n") + 4)));
  s.on("error", (e) => resolve(e.code));
});
(async () => {
  if (!process.env.DOPPEL_APP_SOCKET) {
    try { await fetch("http://app.doppel.test/health"); out.fetch = "connected"; }
    catch (e) { out.fetch = e.cause?.code + " " + e.cause?.message; }
    return console.log(JSON.stringify(out));
  }
  const server = http.createServer((req, res) => res.end("app " + req.headers.host + " " + req.url));
  await new Promise((r) => server.listen({ path: process.env.DOPPEL_APP_SOCKET }, r));
  out.fetch = await (await fetch("http://app.doppel.test/f")).text();
  out.upper = await (await fetch("http://APP.doppel.test./u")).text();
  out.http = await get("http://app.doppel.test/h");
  out.port = await get("http://127.0.0.1:" + process.env.DOPPEL_PORT + "/p");
  out.net = await raw();
  try { await fetch("http://app.doppel.test:8080/x"); out.otherPort = "connected"; }
  catch (e) { out.otherPort = e.cause?.code; }
  server.close();
  console.log(JSON.stringify(out));
})();
`

func appSocketPath(t *testing.T) string {
	b := make([]byte, 8)
	rand.Read(b)
	if runtime.GOOS == "windows" {
		return `\\.\pipe\doppel-shim-test-` + hex.EncodeToString(b)
	}
	dir, err := os.MkdirTemp("", "dp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "app.sock")
}

func TestNodeShimAppHost(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	p, _ := startProxy(t)
	if err := p.AppHost("app.doppel.test"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	opts, err := NodeOptions(dir)
	if err != nil {
		t.Fatal(err)
	}
	run := func(env map[string]string, extra ...string) map[string]string {
		t.Helper()
		cmd := exec.Command("node", "-e", appHostScript)
		cmd.Env = append(os.Environ(), "NODE_OPTIONS="+opts)
		for k, v := range env {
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

	got := run(p.AppEnv(), "DOPPEL_APP_SOCKET="+appSocketPath(t), "DOPPEL_PORT=45678")
	for k, v := range map[string]string{
		"fetch": "app app.doppel.test /f", "upper": "app app.doppel.test. /u", "http": "app app.doppel.test /h",
		"port": "app 127.0.0.1:45678 /p", "net": "app app.doppel.test /raw", "otherPort": "ECONNREFUSED",
	} {
		if got[k] != v {
			t.Errorf("app process: %s = %q, want %q", k, got[k], v)
		}
	}

	got = run(p.Env(), "NO_PROXY=app.doppel.test")
	if !strings.HasPrefix(got["fetch"], "ECONNREFUSED ") || !strings.Contains(got["fetch"], "DOPPEL_APP_URL") {
		t.Errorf("scenario process: fetch = %q", got["fetch"])
	}
	if hosts := strings.Join(p.Hosts(), " "); hosts != "app.doppel.test:80 app.doppel.test:8080" {
		t.Errorf("blocked hosts %q", hosts)
	}
}
