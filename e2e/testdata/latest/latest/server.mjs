// A job monitor that picks the latest row by time, as many apps do:
//
// - POST /pings stores what a job sent.
// - POST /alert reports the latest ping.
// - GET /pings counts them, so a scenario can make extra requests that change nothing.
//
// Times are whole seconds, the coarsest unit in common use, so a clock that moves less than a second
// between requests leaves the rows tied.
import { createServer } from "node:http";
import { DatabaseSync } from "node:sqlite";

const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec(`CREATE TABLE IF NOT EXISTS pings (id INTEGER PRIMARY KEY, body TEXT, created_at INTEGER);
CREATE TABLE IF NOT EXISTS alerts (id INTEGER PRIMARY KEY, text TEXT, created_at INTEGER)`);
const now = () => Math.floor(Date.now() / 1000);

createServer(async (req, res) => {
  let body = "";
  for await (const chunk of req) body += chunk;
  const send = (status, value) => {
    res.writeHead(status, { "Content-Type": "application/json" });
    res.end(JSON.stringify(value));
  };
  switch (`${req.method} ${req.url}`) {
    case "GET /health":
      return send(200, { ok: true });
    case "GET /pings":
      return send(200, { count: db.prepare("SELECT count(*) AS n FROM pings").get().n });
    case "POST /pings":
      db.prepare("INSERT INTO pings (body, created_at) VALUES (?, ?)").run(body, now());
      return send(201, {});
    case "POST /alert": {
      const last = db.prepare("SELECT body FROM pings ORDER BY created_at DESC LIMIT 1").get();
      const text = last.body;
      db.prepare("INSERT INTO alerts (text, created_at) VALUES (?, ?)").run(`Last ping: ${text}`, now());
      return send(201, {});
    }
  }
  send(404, {});
}).listen(process.env.PORT, "127.0.0.1");
