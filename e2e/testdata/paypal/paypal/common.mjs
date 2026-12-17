// What the PayPal fixture's seed and server share: the database, and PayPal's REST API spoken with
// fetch, at PayPal's own sandbox host, which doppel routes to its fake.
import { DatabaseSync } from "node:sqlite";

export const API = "https://api-m.sandbox.paypal.com";

export function openDb() {
  const db = new DatabaseSync(process.env.DATABASE_PATH);
  db.exec(`
    CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT);
    CREATE TABLE IF NOT EXISTS bookings (
      id INTEGER PRIMARY KEY, guest TEXT, amount TEXT, order_id TEXT, status TEXT, capture_id TEXT, refunded TEXT
    );
    CREATE TABLE IF NOT EXISTS events (seq INTEGER PRIMARY KEY, webhook TEXT, type TEXT, resource_id TEXT, verified TEXT);
  `);
  return db;
}

let token;

// paypal calls the API with an access token from the client credentials grant.
export async function paypal(method, path, body, headers = {}) {
  if (!token) {
    const basic = Buffer.from(`${process.env.PAYPAL_CLIENT_ID}:${process.env.PAYPAL_CLIENT_SECRET}`).toString("base64");
    const res = await fetch(`${API}/v1/oauth2/token`, {
      method: "POST", body: "grant_type=client_credentials",
      headers: { Authorization: `Basic ${basic}`, "Content-Type": "application/x-www-form-urlencoded" },
    });
    if (!res.ok) throw new Error(`token: ${res.status} ${await res.text()}`);
    token = (await res.json()).access_token;
  }
  const res = await fetch(API + path, {
    method, body: body === undefined ? undefined : JSON.stringify(body),
    headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json", ...headers },
  });
  const text = await res.text();
  return { status: res.status, body: text ? JSON.parse(text) : null };
}
