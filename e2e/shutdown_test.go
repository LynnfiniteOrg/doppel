package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestGracefulShutdownClosesKeepAlive(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("SIGTERM graceful shutdown is Unix-only")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}

	dir := t.TempDir()
	files := map[string]string{
		"app.cjs": `const http = require("node:http");
const { DatabaseSync } = require("node:sqlite");
const db = new DatabaseSync(process.env.DOPPEL_SQLITE_PATH);
db.exec("CREATE TABLE IF NOT EXISTS requests (id INTEGER PRIMARY KEY, path TEXT)");
db.exec("CREATE TABLE IF NOT EXISTS shutdowns (id INTEGER PRIMARY KEY, phase TEXT)");
const server = http.createServer((req, res) => {
  if (req.url !== "/health") {
    db.prepare("INSERT INTO requests(path) VALUES (?)").run(req.url);
  }
  res.writeHead(200, { "Connection": "keep-alive", "Content-Type": "text/plain" });
  res.end("ok");
});
// Wait for the client to close idle keep-alive sockets rather than killing them
// server-side, matching servers whose graceful shutdown drains open sockets.
server.keepAliveTimeout = 60_000;
server.closeIdleConnections = () => {};
process.on("SIGTERM", () => {
  server.close(() => {
    db.prepare("INSERT INTO shutdowns(phase) VALUES (?)").run(process.env.DOPPEL_FORK || "snapshot");
    db.close();
    console.log("CLEAN_SHUTDOWN");
    process.exit(0);
  });
});
server.listen({ port: Number(process.env.DOPPEL_PORT), host: "127.0.0.1" });
`,
		"hit.cjs": `const phase = process.env.DOPPEL_FORK || "seed";
fetch(process.env.DOPPEL_APP_URL + "/" + phase)
  .then((r) => {
    if (!r.ok) process.exit(1);
    return r.text();
  })
  .catch((err) => {
    console.error(err);
    process.exit(1);
  });
`,
		"doppel.json": `{
  "state": { "type": "sqlite" },
  "snapshot": { "seed": [["node", "hit.cjs"]] },
  "app": {
    "command": ["node", "--experimental-sqlite", "app.cjs"],
    "ready": { "path": "/health", "timeout": "10s" }
  },
  "scenarios": {
    "default": { "command": ["node", "hit.cjs"] }
  }
}`,
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	e := &env{t: t, app: dir, b: backend{"sqlite", "doppel.json"}, store: filepath.Join(dir, "store")}

	snapStart := time.Now()
	snap := e.snapshot("base")
	snapElapsed := time.Since(snapStart)
	if snapElapsed >= 5*time.Second {
		t.Fatalf("snapshot hung during app shutdown: elapsed=%s duration_ms=%d", snapElapsed, snap.DurationMS)
	}
	snapLog, err := os.ReadFile(filepath.Join(snap.Path, "logs", "app.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(snapLog), "CLEAN_SHUTDOWN") {
		t.Fatalf("snapshot app did not complete graceful shutdown; app.log=%q", string(snapLog))
	}

	e.fork("base", "a")
	runStart := time.Now()
	out, exit := e.doppel("run", "a")
	runElapsed := time.Since(runStart)
	if exit != 0 {
		t.Fatalf("run a failed (exit %d): %s", exit, out)
	}
	var runReport struct {
		OK   bool   `json:"ok"`
		Dir  string `json:"dir"`
		Cost *struct {
			Timings struct {
				TeardownMS int64 `json:"teardown_ms"`
			} `json:"timings"`
		} `json:"cost"`
	}
	if err := json.Unmarshal(out, &runReport); err != nil {
		t.Fatalf("parse run output: %v\n%s", err, out)
	}
	if !runReport.OK {
		t.Fatalf("run a was not ok: %s", out)
	}
	if runReport.Cost == nil {
		t.Fatalf("run output missing cost timings: %s", out)
	}
	if runReport.Cost.Timings.TeardownMS >= 1000 {
		t.Fatalf("run teardown hung: teardown_ms=%d elapsed=%s", runReport.Cost.Timings.TeardownMS, runElapsed)
	}
	runLog, err := os.ReadFile(filepath.Join(runReport.Dir, "app.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(runLog), "CLEAN_SHUTDOWN") {
		t.Fatalf("run app did not complete graceful shutdown; app.log=%q", string(runLog))
	}

	tables := e.dump(filepath.Join(e.store, "forks", "a", "state"))
	var phases []string
	for _, table := range tables {
		if table.Name == "shutdowns" {
			for _, row := range table.Rows {
				if phase, ok := row["phase"].(string); ok {
					phases = append(phases, phase)
				}
			}
		}
	}
	if len(phases) != 2 || phases[0] != "snapshot" || phases[1] != "a" {
		t.Fatalf("want graceful shutdown records [snapshot a], got %v", phases)
	}
}
