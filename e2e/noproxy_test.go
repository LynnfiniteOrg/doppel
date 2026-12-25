package e2e

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const noProxyNodeApp = `
const http = require("node:http");
const get = (url) => new Promise((resolve) => {
  http.get(url, (res) => { res.resume(); resolve(res.statusCode); }).on("error", () => resolve(0));
});
const outside = "http://outside.vendor.test/";
if (process.argv[2] === "child") {
  get(outside);
} else {
  require("node:fs").writeFileSync(process.env.DOPPEL_SQLITE_PATH, "");
  const second = http.createServer((req, res) => res.end("ok")).listen(0, "127.0.0.1", () => {
    const port = second.address().port;
    http.createServer(async (req, res) => {
      const child = require("node:child_process").spawn(process.execPath, [__filename, "child"]);
      await new Promise((resolve) => child.on("exit", resolve));
      res.end(JSON.stringify({
        outside: await get(outside), fake: await get(process.env.DOPPEL_FAKE_WEBHOOKS_URL + "/x"),
        ip: await get("http://127.0.0.1:" + port), localhost: await get("http://localhost:" + port),
      }));
    }).listen(process.env.DOPPEL_PORT, "127.0.0.1", () => console.log("APP_READY"));
  });
}
`

const noProxyPythonApp = `
import http.server, json, os, subprocess, sys, threading, urllib.error, urllib.request

def get(url):
    try:
        with urllib.request.urlopen(url, timeout=10) as r:
            return r.status
    except urllib.error.HTTPError as e:
        return e.code
    except OSError:
        return 0

OUTSIDE = "http://outside.vendor.test/"
if sys.argv[1:] == ["child"]:
    get(OUTSIDE)
    sys.exit()

class Second(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.answer(b"ok")
    def answer(self, body):
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, *args):
        pass

class App(Second):
    def do_GET(self):
        subprocess.run([sys.executable, __file__, "child"], check=True)
        self.answer(json.dumps({
            "outside": get(OUTSIDE), "fake": get(os.environ["DOPPEL_FAKE_WEBHOOKS_URL"] + "/x"),
            "ip": get(f"http://127.0.0.1:{port}"), "localhost": get(f"http://localhost:{port}"),
        }).encode())

open(os.environ["DOPPEL_SQLITE_PATH"], "w").close()
second = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Second)
port = second.server_address[1]
threading.Thread(target=second.serve_forever, daemon=True).start()
app = http.server.ThreadingHTTPServer(("127.0.0.1", int(os.environ["DOPPEL_PORT"])), App)
print("APP_READY", flush=True)
app.serve_forever()
`

const noProxyRubyApp = `
require "json"
require "net/http"
require "rbconfig"
require "socket"

def get(url)
  Net::HTTP.get_response(URI(url)).code.to_i
rescue SystemCallError, SocketError, IOError, Timeout::Error
  0
end

OUTSIDE = "http://outside.vendor.test/"
if ARGV == ["child"]
  get(OUTSIDE)
  exit
end

def serve(server)
  loop do
    client = server.accept
    nil until ["\r\n", nil].include?(client.gets)
    body = yield
    client.write("HTTP/1.1 200 OK\r\nContent-Length: #{body.bytesize}\r\nConnection: close\r\n\r\n#{body}")
    client.close
  end
end

$stdout.sync = true
trap("TERM") { exit 0 }
File.write(ENV.fetch("DOPPEL_SQLITE_PATH"), "")
second = TCPServer.new("127.0.0.1", 0)
port = second.addr[1]
Thread.new { serve(second) { "ok" } }
app = TCPServer.new("127.0.0.1", Integer(ENV.fetch("DOPPEL_PORT")))
puts "APP_READY"
serve(app) do
  system(RbConfig.ruby, __FILE__, "child")
  JSON.generate(
    outside: get(OUTSIDE), fake: get(ENV.fetch("DOPPEL_FAKE_WEBHOOKS_URL") + "/x"),
    ip: get("http://127.0.0.1:#{port}"), localhost: get("http://localhost:#{port}")
  )
end
`

func TestNodeAppNoProxyIsIgnored(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	checkAppNoProxy(t, "node", "app.cjs", noProxyNodeApp)
}

func TestPythonAppNoProxyIsIgnored(t *testing.T) {
	t.Parallel()
	checkAppNoProxy(t, findPython3(t), "app.py", noProxyPythonApp)
}

func TestRubyAppNoProxyIsIgnored(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("host Ruby apps need Unix sockets")
	}
	if _, err := exec.LookPath("ruby"); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("ruby is not installed on CI")
		}
		t.Skip("ruby is not installed")
	}
	checkAppNoProxy(t, "ruby", "app.rb", noProxyRubyApp)
}

func checkAppNoProxy(t *testing.T, program, file, source string) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("the scenario needs node")
	}
	const noProxy = "*,.vendor.test,doppel-fake-webhooks"
	for _, where := range []string{"env", "app.env", "start command", "start script"} {
		t.Run(where, func(t *testing.T) {
			command, topEnv, appEnv := []string{program, file}, map[string]string{}, map[string]string{}
			files := map[string]string{file: source}
			switch where {
			case "env":
				topEnv["NO_PROXY"], topEnv["no_proxy"] = noProxy, noProxy
			case "app.env":
				appEnv["NO_PROXY"], appEnv["no_proxy"] = noProxy, noProxy
			default:
				if runtime.GOOS == "windows" {
					t.Skip("needs a Unix shell")
				}
				run := "exec " + program + " " + file
				command = []string{"sh", "-c", "NO_PROXY='" + noProxy + "' no_proxy='" + noProxy + "' " + run}
				if where == "start script" {
					command = []string{"sh", "start.sh"}
					files["start.sh"] = "set -a\n. ./.env\nset +a\n" + run + "\n"
					files[".env"] = "NO_PROXY='" + noProxy + "'\nno_proxy='" + noProxy + "'\n"
				}
			}
			cfg, err := json.Marshal(map[string]any{
				"name": "no-proxy", "state": map[string]any{"type": "sqlite"}, "clock": "2026-01-05T09:00:00Z", "seed": "doppel",
				"env": topEnv, "fakes": map[string]any{"webhooks": map[string]any{}},
				"app":       map[string]any{"command": command, "env": appEnv, "ready": map[string]any{"log": "APP_READY", "timeout": "30s"}},
				"scenarios": map[string]any{"default": map[string]any{"command": []string{"node", "scenario.mjs"}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			files["doppel.json"] = string(cfg)
			files["scenario.mjs"] = `console.log(await (await fetch(process.env.DOPPEL_APP_URL + "/call")).text());`
			dir := t.TempDir()
			for name, content := range files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			e := &env{t: t, b: backend{"sqlite", "doppel.json"}, app: dir, store: filepath.Join(t.TempDir(), "store")}
			e.snapshot("base")
			r := e.run(e.fork("base", "f").Name, "")

			var got map[string]int
			if err := json.Unmarshal([]byte(strings.TrimSpace(r.Output)), &got); err != nil {
				t.Fatalf("scenario output %q: %v", r.Output, err)
			}
			if got["outside"] == 200 || got["fake"] != 200 || got["ip"] != 200 || got["localhost"] != 200 {
				t.Errorf("the app got %v", got)
			}
			if len(r.Blocked) != 1 || r.Blocked[0] != "outside.vendor.test:80" {
				t.Errorf("blocked hosts %q", r.Blocked)
			}
			if want := map[string]int{"app": 1, "blocked": 2, "webhooks": 1}; !maps.Equal(r.Calls, want) {
				t.Errorf("calls %v, want %v", r.Calls, want)
			}
		})
	}
}
