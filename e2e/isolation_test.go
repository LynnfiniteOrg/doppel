package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSideEffectingReadiness(t *testing.T) {
	t.Parallel()
	e := trafficEnv(t, []string{"node", "--experimental-sqlite", "app.cjs"}, map[string]any{"log": "APP_READY"}, false, map[string]string{
		"app.cjs": `const http = require("node:http");
const { DatabaseSync } = require("node:sqlite");
const db = new DatabaseSync(process.env.DOPPEL_SQLITE_PATH);
db.exec("CREATE TABLE IF NOT EXISTS requests (id INTEGER PRIMARY KEY, path TEXT)");
let ready = false;
const server = http.createServer((req, res) => {
 db.prepare("INSERT INTO requests(path) VALUES (?)").run(req.url);
 res.statusCode = !ready ? 503 : 200;
 res.end("ok");
});
server.listen(Number(process.env.DOPPEL_PORT), "127.0.0.1", () => {
 setTimeout(() => { ready = true; console.log("APP_READY"); }, Number(process.env.WARMUP || 0));
});
`,
	})
	e.extras = []string{"WARMUP=0"}
	e.run("a", "")
	e.extras = []string{"WARMUP=600"}
	e.run("b", "")
	if d := e.diff("a", "b"); !d.Equal {
		t.Fatalf("readiness attempts changed same-code state: %+v", d)
	}
	for _, table := range e.dump(filepath.Join(e.store, "forks", "b", "state")) {
		if table.Name == "requests" && len(table.Rows) != 1 {
			t.Fatalf("got %d requests; only the scenario may reach this app", len(table.Rows))
		}
	}
}

func TestNativeTCPIsolation(t *testing.T) {
	e := trafficEnv(t, []string{"python3", "app.py"}, map[string]any{"log": "APP_READY"}, true, map[string]string{
		"app.py": `import os, sqlite3
from http.server import BaseHTTPRequestHandler, HTTPServer
db = sqlite3.connect(os.environ["DOPPEL_SQLITE_PATH"])
db.execute("CREATE TABLE IF NOT EXISTS requests (id INTEGER PRIMARY KEY, path TEXT)")
db.commit()
class Handler(BaseHTTPRequestHandler):
 def do_GET(self):
  db.execute("INSERT INTO requests(path) VALUES (?)", (self.path,))
  db.commit()
  self.send_response(200)
  self.send_header("X-Doppel-Fixture", "native-ingress-test")
  self.end_headers()
  self.wfile.write(b"ok")
server = HTTPServer(("127.0.0.1", int(os.environ["DOPPEL_PORT"])), Handler)
with open("port-" + os.environ.get("DOPPEL_FORK", "snapshot"), "w") as f:
 f.write(os.environ["DOPPEL_APP_URL"])
print("APP_READY", flush=True)
server.serve_forever()
`,
	})
	e.run("a", "")
	portFile := filepath.Join(e.app, "port-b")
	probeCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type probes struct {
		attempts int
		reached  bool
	}
	result := make(chan probes, 1)
	go func() {
		var p probes
		client := &http.Client{Transport: &http.Transport{}, Timeout: 100 * time.Millisecond}
		defer client.CloseIdleConnections()
		defer func() { result <- p }()
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-probeCtx.Done():
				return
			case <-ticker.C:
				data, err := os.ReadFile(portFile)
				if err != nil {
					continue
				}
				p.attempts++
				resp, err := client.Get(strings.TrimSpace(string(data)) + "/")
				if err == nil {
					p.reached = p.reached || resp.Header.Get("X-Doppel-Fixture") == "native-ingress-test"
					resp.Body.Close()
				}
			}
		}
	}()
	e.run("b", "")
	cancel()
	p := <-result
	if p.attempts == 0 {
		t.Fatal("the external prober did not attempt any connections")
	}
	if p.reached {
		t.Fatal("an external probe reached the app inside its private network")
	}
	if d := e.diff("a", "b"); !d.Equal {
		t.Fatalf("external probes changed same-code state: %+v", d)
	}
}

func requireContainer(t *testing.T) string {
	t.Helper()
	image := os.Getenv("DOPPEL_CONTAINER_IMAGE")
	if image == "" {
		if os.Getenv("DOPPEL_REQUIRE_CONTAINER") == "1" {
			t.Fatal("set DOPPEL_CONTAINER_IMAGE to a locally built runtime image")
		}
		t.Skip("requires a local Docker daemon and DOPPEL_CONTAINER_IMAGE; see docs/runtime.md")
	}
	return image
}

func trafficEnv(t *testing.T, command []string, ready map[string]any, isolated bool, files map[string]string) *env {
	t.Helper()
	image := ""
	if isolated {
		image = requireContainer(t)
	}
	dir := t.TempDir()
	files["scenario.cjs"] = `(async () => {
 await new Promise(resolve => setTimeout(resolve, 400));
 const r = await fetch(process.env.DOPPEL_APP_URL + "/scenario");
 if (!r.ok) throw Error("scenario reached an unready app");
})().catch(err => { console.error(err); process.exitCode = 1; });
`
	ready["timeout"] = "10s"
	cfg := map[string]any{
		"state":     map[string]any{"type": "sqlite"},
		"app":       map[string]any{"command": command, "ready": ready},
		"scenarios": map[string]any{"default": map[string]any{"command": []string{"node", "scenario.cjs"}}},
	}
	if isolated {
		cfg["runtime"] = map[string]any{"image": image, "env": []string{"WARMUP"}}
	}
	for name, contents := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "doppel.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, app: dir, b: backend{"sqlite", "doppel.json"}, store: filepath.Join(dir, "store")}
	e.snapshot("base")
	e.fork("base", "a")
	e.fork("base", "b")
	return e
}

func TestContainerPostgres(t *testing.T) {
	t.Parallel()
	image := requireContainer(t)
	e := newEnv(t, backend{"postgres", "doppel.postgres.json"})
	e.app = wholeApp(t)
	path := filepath.Join(e.app, e.b.config)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["runtime"] = map[string]any{"image": image}
	data, err = json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	e.snapshot("base")
	e.fork("base", "a")
	e.fork("base", "b")
	e.run("a", "")
	e.run("b", e.app)
	if d := e.diff("a", "b"); !d.Equal {
		t.Fatalf("same-code container Postgres diff: %+v", d)
	}
}

func TestAppCallsItself(t *testing.T) {
	t.Parallel()
	e := trafficEnv(t, []string{"node", "app.cjs"}, map[string]any{"tcp": true}, false, map[string]string{
		"app.cjs": `const http = require("node:http");
const server = http.createServer(async (req, res) => {
 if (req.url === "/inner") return res.end("inner-ok");
 try {
  const inner = await (await fetch(process.env.DOPPEL_APP_URL + "/inner")).text();
  const viaHttp = await new Promise((resolve, reject) =>
   http.get(process.env.DOPPEL_APP_URL + "/inner", (r) => { let b = ""; r.on("data", (c) => b += c); r.on("end", () => resolve(b)); }).on("error", reject));
  res.statusCode = inner === "inner-ok" && viaHttp === "inner-ok" ? 200 : 500;
  res.end(inner + " " + viaHttp);
 } catch (err) {
  res.statusCode = 500;
  res.end("self-call failed: " + err.message);
 }
});
server.listen(Number(process.env.DOPPEL_PORT), "127.0.0.1");
`,
	})
	e.run("a", "")
}
