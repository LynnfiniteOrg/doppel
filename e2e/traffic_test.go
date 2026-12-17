package e2e

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUncontrolledTrafficAndSlowReadiness(t *testing.T) {
	t.Parallel()
	for _, tcp := range []bool{false, true} {
		name := "http"
		if tcp {
			name = "tcp"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			files := map[string]string{
				"app.cjs": `const http = require("node:http");
const fs = require("node:fs");
const { DatabaseSync } = require("node:sqlite");
const db = new DatabaseSync(process.env.DOPPEL_SQLITE_PATH);
db.exec("CREATE TABLE IF NOT EXISTS requests (id INTEGER PRIMARY KEY, path TEXT)");
fs.writeFileSync("port", process.env.DOPPEL_APP_URL);
const server = http.createServer((req,res) => {
 db.prepare("INSERT INTO requests(path) VALUES (?)").run(req.url);
 // The listener accepts connections long before the health response completes.
 // The old 2s request timeout used to abandon this and send more requests.
 setTimeout(() => res.end("ok"), req.url === "/health" ? Number(process.env.DELAY || 10) : 0);
});
server.listen({port: Number(process.env.DOPPEL_PORT), host: "127.0.0.1"});
`,
				"scenario.cjs": `const fs = require("node:fs");
const { spawnSync } = require("node:child_process");
const url = process.env.DOPPEL_APP_URL;
if (process.env.PROBE) {
 const probe = spawnSync(process.execPath, ["-e", ` + "`" + `
(async () => {
 try { await fetch(process.argv[1]); process.exit(2); } catch {}
 const r = await fetch(new URL("/", process.argv[2]));
 if (r.status !== 404) process.exit(3);
})().catch(() => process.exit(4));
` + "`" + `, fs.readFileSync("port","utf8"), url], {env: {...process.env, NODE_OPTIONS: ""}});
 if (probe.status !== 0) throw Error("probe reached app or proxy: " + probe.status);
}
fetch(url + "/scenario").then(r => { if (!r.ok) process.exit(1); }).catch(() => process.exit(1));
`,
			}
			ready := `"path":"/health"`
			if tcp {
				ready = `"tcp":true`
			}
			files["doppel.json"] = `{"state":{"type":"sqlite"},"app":{"command":["node","--experimental-sqlite","app.cjs"],"ready":{` + ready + `,"timeout":"10s"}},"scenarios":{"default":{"command":["node","scenario.cjs"]}}}`
			for name, data := range files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			e := &env{t: t, app: dir, b: backend{"sqlite", "doppel.json"}, store: filepath.Join(dir, "store")}
			e.snapshot("base")
			e.fork("base", "a")
			e.fork("base", "b")
			e.extras = []string{"DELAY=10"}
			e.run("a", "")
			e.extras = []string{"DELAY=2500", "PROBE=1"}
			e.run("b", "")
			if d := e.diff("a", "b"); !d.Equal {
				t.Fatalf("uncontrolled traffic or readiness changed state: %+v", d)
			}

			tables := e.dump(filepath.Join(e.store, "forks", "b", "state"))
			want := 3
			if tcp {
				want = 1
			}
			for _, table := range tables {
				if table.Name == "requests" && len(table.Rows) != want {
					t.Fatalf("got %d requests, want %d", len(table.Rows), want)
				}
			}
		})
	}
}
