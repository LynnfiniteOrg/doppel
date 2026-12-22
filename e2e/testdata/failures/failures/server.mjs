import http from "node:http";
import { DatabaseSync } from "node:sqlite";

const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec("CREATE TABLE IF NOT EXISTS notes (id INTEGER PRIMARY KEY, text TEXT)");
const LATEST = "first draft";
const LATEST_IN_CONTROL = LATEST;
const LIMIT = 20_000;
const logins = new Map();

http.createServer((req, res) => {
  const send = (status, body) => { res.writeHead(status, { "content-type": "text/plain" }); res.end(body); };
  const token = req.headers.authorization;
  if (req.url === "/") return send(200, "up");
  if (req.url === "/login") {
    const issued = `token-${logins.size}`;
    logins.set(issued, Date.now());
    return send(200, issued);
  }
  if (req.url === "/latest") return send(200, process.env.DATABASE_PATH.includes("-control") ? LATEST_IN_CONTROL : LATEST);
  if (!["/notes", "/logout", "/report"].includes(req.url)) return send(404, "not found");
  if (!logins.has(token) || Date.now() - logins.get(token) > LIMIT) return send(401, "log in");
  if (req.url === "/logout") { logins.delete(token); return send(204); }
  if (req.url === "/report") return send(200, LATEST);
  db.prepare("INSERT INTO notes (text) VALUES (?)").run("note");
  send(201, "saved");
}).listen(process.env.PORT);
