// What the Paddle fixture's seed and server share: the database, and Paddle Billing's API spoken
// with fetch, at Paddle's own sandbox host, which doppel routes to its fake.
import { createHmac, timingSafeEqual } from "node:crypto";
import { DatabaseSync } from "node:sqlite";

export const API = "https://sandbox-api.paddle.com";

export function openDb() {
  const db = new DatabaseSync(process.env.DATABASE_PATH);
  db.exec(`
    CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT);
    CREATE TABLE IF NOT EXISTS users (
      id INTEGER PRIMARY KEY, email TEXT, customer_id TEXT, subscription_id TEXT, status TEXT, seats INTEGER, scheduled TEXT, refunded TEXT
    );
    CREATE TABLE IF NOT EXISTS payments (transaction_id TEXT PRIMARY KEY, user_id TEXT, origin TEXT, total TEXT, earnings TEXT);
    CREATE TABLE IF NOT EXISTS events (seq INTEGER PRIMARY KEY, destination TEXT, type TEXT, entity_id TEXT);
  `);
  return db;
}

export async function paddle(method, path, body) {
  const res = await fetch(API + path, {
    method, body: body === undefined ? undefined : JSON.stringify(body),
    headers: { Authorization: `Bearer ${process.env.PADDLE_API_KEY}`, "Content-Type": "application/json" },
  });
  const out = res.status === 204 ? null : await res.json();
  if (!res.ok) throw new Error(`${method} ${path}: ${res.status} ${JSON.stringify(out)}`);
  return out;
}

// verify checks Paddle-Signature as Paddle's SDKs do: an HMAC-SHA256 of "<ts>:<body>", and a
// timestamp within five seconds of now.
export function verify(raw, header, secret) {
  const parts = Object.fromEntries(String(header ?? "").split(";").map((p) => p.split("=")));
  if (!parts.ts || !parts.h1) return false;
  if (Math.abs(Date.now() - Number(parts.ts) * 1000) > 5000) return false;
  const want = createHmac("sha256", secret).update(`${parts.ts}:${raw}`).digest("hex");
  return want.length === parts.h1.length && timingSafeEqual(Buffer.from(want), Buffer.from(parts.h1));
}
