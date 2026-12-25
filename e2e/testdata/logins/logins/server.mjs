// An app with sign-ins. A login's token is in the answer, in the sessions table and on a debug page
// that lists cookies as text; a password reset puts another one in an e-mailed link. Every value is
// made up. An app registration has a secret and a private key. TOKENS says who gets which token, so a test can swap two people.
import { createServer } from "node:http";
import { DatabaseSync } from "node:sqlite";

const TOKENS = { ana: "madeUpAna7sQpX3bLm9", ben: "madeUpBen4nHc6TyD1f" };
const RESET = "madeUpReset+5/kWz8==";
const CLIENT_SECRET = "madeUpSecret-one";
const SEED = "madeUpKeyA";
const KEY = [`-----BEGIN ${"PRIVATE"} KEY-----`, ...[1, 2, 3].map((n) => `${SEED}${n}${"x7Qp".repeat(20)}`.slice(0, 64)), `-----END ${"PRIVATE"} KEY-----`, ""].join("\n");

const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec("CREATE TABLE IF NOT EXISTS sessions (name TEXT PRIMARY KEY, token TEXT NOT NULL, password TEXT NOT NULL)");
db.exec("CREATE TABLE IF NOT EXISTS apps (id INTEGER PRIMARY KEY, client_secret TEXT NOT NULL, private_key TEXT NOT NULL)");

async function route(method, path, body) {
  if (path === "/health") return "ok";
  if (path === "/login") {
    const token = TOKENS[body.name];
    db.prepare("INSERT INTO sessions (name, token, password) VALUES (?, ?, ?)").run(body.name, token, body.password);
    return { name: body.name, token, order: "ord_20260105_0042" };
  }
  if (path === "/apps") {
    db.prepare("INSERT INTO apps (id, client_secret, private_key) VALUES (1, ?, ?)").run(CLIENT_SECRET, KEY);
    return { id: 1, client_secret: CLIENT_SECRET, publishable_key: "pk_test_shown_1", private_key: KEY };
  }
  if (path === "/forgot") {
    const link = `https://app.example.com/reset?token=${encodeURIComponent(RESET)}&lang=en`;
    const res = await fetch(process.env.MAIL_URL + "/emails", {
      method: "POST",
      headers: { "content-type": "application/json", authorization: "Bearer re_doppel" },
      body: JSON.stringify({ from: "app@example.com", to: "ana@example.com", subject: "New password", text: `Hello Ana,\nopen ${link}\n` }),
    });
    return { sent: res.ok };
  }
  const rows = db.prepare("SELECT name, token FROM sessions ORDER BY name").all();
  return rows.map((r) => `${r.name}: Set-Cookie: sid=${r.token}; Path=/; HttpOnly`).join("\n") + "\n";
}

createServer(async (req, res) => {
  let raw = "";
  for await (const chunk of req) raw += chunk;
  const out = await route(req.method, new URL(req.url, "http://app").pathname, raw ? JSON.parse(raw) : {});
  const text = typeof out === "string";
  res.writeHead(200, { "Content-Type": text ? "text/plain" : "application/json" });
  res.end(text ? out : JSON.stringify(out));
}).listen(Number(process.env.PORT));
