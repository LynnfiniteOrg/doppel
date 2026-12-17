// An app that compresses its responses, as compression middleware does: gzip when the client
// accepts it, deflate when only that, otherwise none. One answer names a fake's URL, which has a
// new port in every run.
import { createServer } from "node:http";
import { DatabaseSync } from "node:sqlite";
import { gzipSync, deflateSync } from "node:zlib";

const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec("CREATE TABLE IF NOT EXISTS notes (id INTEGER PRIMARY KEY, text TEXT NOT NULL)");
const GREETING = "hello";

function send(req, res, status, type, text) {
  const accept = String(req.headers["accept-encoding"] ?? "");
  const offers = (c) => accept.split(",").some((p) => p.trim().split(";")[0].toLowerCase() === c);
  const headers = { "Content-Type": type };
  let body = Buffer.from(text);
  if (offers("gzip")) {
    body = gzipSync(body);
    headers["Content-Encoding"] = "gzip";
  } else if (offers("deflate")) {
    body = deflateSync(body);
    headers["Content-Encoding"] = "deflate";
  }
  res.writeHead(status, headers);
  res.end(body);
}

createServer(async (req, res) => {
  const url = new URL(req.url, "http://app");
  const seen = String(req.headers["accept-encoding"] ?? "");
  if (url.pathname === "/health") return send(req, res, 200, "text/plain", "ok");
  if (url.pathname === "/config") {
    return send(req, res, 200, "application/json", JSON.stringify({ greeting: GREETING, verify_url: process.env.CAPTCHA_BASE + "/siteverify", accept_encoding: seen }));
  }
  if (url.pathname === "/page") {
    return send(req, res, 200, "text/html", `<h1>${GREETING}</h1>\n<p>Verify at <a href="${process.env.CAPTCHA_BASE}/siteverify">the provider</a>.</p>\n<p>Asked for: ${seen}</p>\n`);
  }
  if (url.pathname === "/notes" && req.method === "POST") {
    let text = "";
    for await (const chunk of req) text += chunk;
    const { lastInsertRowid } = db.prepare("INSERT INTO notes (text) VALUES (?)").run(JSON.parse(text).text);
    return send(req, res, 201, "application/json", JSON.stringify({ id: Number(lastInsertRowid), greeting: GREETING }));
  }
  send(req, res, 404, "application/json", JSON.stringify({ error: "not found" }));
}).listen(Number(process.env.PORT));
