// A small shop on serverless-style services, speaking Upstash's wire protocols with Node's fetch as
// @upstash/redis, @upstash/ratelimit and @upstash/qstash do. Orders are rate limited per customer
// with @upstash/ratelimit's fixed window script (EVALSHA, then EVAL on NOSCRIPT), cached in Redis,
// counted in a hash and a sorted set, and handed to fulfilment through QStash, whose delivery the
// shop verifies (Upstash-Signature) before marking the order fulfilled.
import { createServer } from "node:http";
import crypto from "node:crypto";
import { DatabaseSync } from "node:sqlite";
import { FIXED_WINDOW, FIXED_WINDOW_SCRIPT } from "./ratelimit.mjs";

const LIMIT = 2; // orders per customer per window
const WINDOW = Number(process.env.RATE_WINDOW_MS ?? 60000); // a minute by default
const PUBLIC = "https://shop.example.com";
const REDIS = process.env.UPSTASH_REDIS_REST_URL;
const QSTASH = process.env.QSTASH_URL;

const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec(`
  CREATE TABLE IF NOT EXISTS orders (id INTEGER PRIMARY KEY, customer TEXT NOT NULL, item TEXT NOT NULL, qty INTEGER NOT NULL,
    message TEXT, fulfilled INTEGER NOT NULL DEFAULT 0, retried TEXT, verified TEXT);
`);

async function redis(...command) {
  const res = await fetch(REDIS, {
    method: "POST",
    headers: { Authorization: `Bearer ${process.env.UPSTASH_REDIS_REST_TOKEN}`, "Content-Type": "application/json", "Upstash-Encoding": "base64" },
    body: JSON.stringify(command),
  });
  const json = await res.json();
  if (json.error) throw new Error(json.error);
  return decode(json.result);
}

// Upstash-Encoding: base64 encodes every string but OK.
function decode(v) {
  if (Array.isArray(v)) return v.map(decode);
  if (typeof v === "string" && v !== "OK") return Buffer.from(v, "base64").toString();
  return v;
}

async function limit(customer) {
  const window = WINDOW;
  const key = `ratelimit:${customer}:${Math.floor(Date.now() / window)}`;
  let reply;
  try {
    reply = await redis("EVALSHA", FIXED_WINDOW, 1, key, LIMIT, window, 1);
  } catch (e) {
    if (!String(e.message).includes("NOSCRIPT")) throw e;
    reply = await redis("EVAL", FIXED_WINDOW_SCRIPT, 1, key, LIMIT, window, 1);
  }
  const [used, max] = reply;
  return { success: used <= max, remaining: Math.max(0, max - used) };
}

async function order({ customer, item, qty }) {
  const rl = await limit(customer);
  if (!rl.success) return [429, { error: "rate limited", remaining: rl.remaining }];
  const { lastInsertRowid: id } = db.prepare("INSERT INTO orders (customer, item, qty) VALUES (?, ?, ?)").run(customer, item, qty);
  await redis("SET", `order:${id}`, JSON.stringify({ id: Number(id), customer, item, qty, status: "new" }), "EX", 3600);
  await redis("HINCRBY", `customer:${customer}`, "orders", 1);
  await redis("ZINCRBY", "leaderboard", qty, customer);
  const res = await fetch(`${QSTASH}/v2/publish/${PUBLIC}/api/fulfil`, {
    method: "POST",
    headers: { Authorization: `Bearer ${process.env.QSTASH_TOKEN}`, "Content-Type": "application/json", "Upstash-Retries": "2", "Upstash-Delay": "30s" },
    body: JSON.stringify({ order: Number(id) }),
  });
  const published = await res.json();
  if (!res.ok) throw new Error(`publish: ${res.status} ${JSON.stringify(published)}`);
  db.prepare("UPDATE orders SET message = ? WHERE id = ?").run(published.messageId, id);
  return [201, { id: Number(id), remaining: rl.remaining }];
}

// The file's name is one part of the address, even with a slash in it.
async function share({ name }) {
  const headers = { Authorization: `Bearer ${process.env.QSTASH_TOKEN}` };
  for (const [path, more] of [
    [`publish/${PUBLIC}/files/${encodeURIComponent(name)}`, {}],
    [`schedules/${PUBLIC}/report?page=1`, { "Upstash-Cron": "0 3 * * *", "Upstash-Schedule-Id": "report" }],
  ]) {
    const res = await fetch(`${QSTASH}/v2/${path}`, { method: "POST", headers: { ...headers, ...more } });
    if (!res.ok) throw new Error(`${path}: ${res.status} ${await res.text()}`);
  }
  return [201, { shared: name }];
}

const b64url = (b) => Buffer.from(b).toString("base64url");

// verify checks an Upstash-Signature as @upstash/qstash's Receiver does.
function verify(signature, body, url) {
  const [header, payload, sig] = (signature ?? "").split(".");
  for (const key of [process.env.QSTASH_CURRENT_SIGNING_KEY, process.env.QSTASH_NEXT_SIGNING_KEY]) {
    const mac = b64url(crypto.createHmac("sha256", key).update(`${header}.${payload}`).digest());
    if (mac !== sig) continue;
    const claims = JSON.parse(Buffer.from(payload, "base64url").toString());
    const now = Math.floor(Date.now() / 1000);
    if (claims.iss !== "Upstash") return "issuer";
    if (claims.sub !== url) return `subject ${claims.sub}`;
    if (now < claims.nbf || now > claims.exp) return "expired";
    if (claims.body.replace(/=+$/, "") !== b64url(crypto.createHash("sha256").update(body).digest())) return "body hash";
    return "yes";
  }
  return "signature";
}

async function fulfil(req, body) {
  const verified = verify(req.headers["upstash-signature"], body, PUBLIC + req.url);
  if (verified !== "yes") return [401, { error: verified }];
  const { order: id } = JSON.parse(body);
  const cached = JSON.parse(await redis("GET", `order:${id}`));
  await redis("SET", `order:${id}`, JSON.stringify({ ...cached, status: "fulfilled" }), "KEEPTTL");
  db.prepare("UPDATE orders SET fulfilled = 1, retried = ?, verified = ? WHERE id = ?").run(req.headers["upstash-retried"], verified, id);
  return [200, { fulfilled: id }];
}

createServer(async (req, res) => {
  const chunks = [];
  for await (const c of req) chunks.push(c);
  const body = Buffer.concat(chunks).toString();
  let status = 404, out = { error: "not found" };
  try {
    if (req.url === "/health") [status, out] = [200, { ok: true }];
    // A flash message that lives 30 seconds, for a clock that moves.
    else if (req.method === "POST" && req.url === "/flash") [status, out] = [201, { set: await redis("SET", "flash", "Order placed", "EX", 30) }];
    else if (req.method === "GET" && req.url === "/flash") [status, out] = [200, { flash: await redis("GET", "flash") }];
    else if (req.method === "POST" && req.url === "/orders") [status, out] = await order(JSON.parse(body));
    else if (req.method === "POST" && req.url === "/api/fulfil") [status, out] = await fulfil(req, body);
    else if (req.method === "POST" && req.url === "/files") [status, out] = await share(JSON.parse(body));
    else if (req.method === "POST" && req.url.startsWith("/files/")) [status, out] = [200, { file: req.url }];
  } catch (e) {
    [status, out] = [500, { error: String(e.message) }];
  }
  res.writeHead(status, { "Content-Type": "application/json" });
  res.end(JSON.stringify(out));
}).listen(process.env.PORT);
