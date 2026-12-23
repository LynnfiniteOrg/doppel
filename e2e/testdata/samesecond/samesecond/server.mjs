// Code whose bugs show only when requests share the same second. A test plants one by naming it in `bug`:
//
// - tie: the newest note is picked by time alone, so notes saved in one second have no clear order.
// - cache: a one-second cache forgets which user it was for.
// - limit: the limit is 4 a second instead of 2.
// - strict: the limit is 1 a second instead of 2, which fails the scenario that needs 2.
// - once: like tie, but only in the first run of this checkout that hits it.
import { existsSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { DatabaseSync } from "node:sqlite";

const bug = "";
const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec("CREATE TABLE IF NOT EXISTS notes (id INTEGER PRIMARY KEY, body TEXT, created_at TEXT)");
const allowed = { limit: 4, strict: 1 }[bug] ?? 2;
const cache = new Map();
let window = { start: 0, n: 0 };
let expires = 0;

const newest = (ties) => db.prepare(`SELECT body FROM notes ORDER BY created_at DESC, id ${ties} LIMIT 1`).get().body;
const firstRun = () => {
  const [a, b] = db.prepare("SELECT created_at FROM notes").all();
  if (a.created_at !== b.created_at || existsSync("samesecond/ran")) return false;
  writeFileSync("samesecond/ran", "");
  return true;
};

createServer(async (req, res) => {
  let body = "";
  for await (const chunk of req) body += chunk;
  const send = (status, value) => {
    res.writeHead(status, { "Content-Type": "application/json" });
    res.end(JSON.stringify(value));
  };
  const now = Date.now();
  switch (req.url) {
    case "/health":
      return send(200, {});
    case "/notes":
      db.prepare("INSERT INTO notes (body, created_at) VALUES (?, ?)").run(body, new Date(now).toISOString());
      return send(201, {});
    case "/newest":
      return send(200, { newest: newest(bug === "tie" || (bug === "once" && firstRun()) ? "ASC" : "DESC") });
    case "/total": {
      const key = bug === "cache" ? "total" : body;
      const hit = cache.get(key);
      if (hit && now - hit.at < 1000) return send(200, hit.value);
      cache.set(key, { at: now, value: { user: body } });
      return send(200, { user: body });
    }
    case "/try":
      if (now - window.start >= 1000) window = { start: now, n: 0 };
      return send(++window.n > allowed ? 429 : 200, {});
    case "/login":
      expires = now + 2000;
      return send(200, {});
    case "/expired":
      return send(200, { expired: now >= expires });
  }
  send(404, {});
}).listen(process.env.PORT, "127.0.0.1");
