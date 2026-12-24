// What the billing fixture's seed and server share: the database and the official Stripe SDK,
// pointed at doppel's fake through the SDK's own host, port and protocol settings.
import Stripe from "stripe";
import { DatabaseSync } from "node:sqlite";

export function stripeClient(options = {}) {
  const base = new URL(process.env.STRIPE_API_BASE ?? "https://api.stripe.com");
  const protocol = base.protocol === "http:" ? "http" : "https";
  return new Stripe(process.env.STRIPE_SECRET_KEY ?? "sk_test_missing", {
    host: base.hostname,
    port: Number(base.port || (protocol === "http" ? 80 : 443)),
    protocol,
    ...options,
  });
}

export function openDb() {
  const db = new DatabaseSync(process.env.DATABASE_PATH);
  db.exec(`
    CREATE TABLE IF NOT EXISTS users (
      id INTEGER PRIMARY KEY, email TEXT NOT NULL, customer_id TEXT, subscription_id TEXT, plan TEXT, status TEXT
    );
    CREATE TABLE IF NOT EXISTS subscriptions (
      id TEXT PRIMARY KEY, customer_id TEXT, status TEXT, price_id TEXT, cancel_at_period_end INTEGER
    );
    CREATE TABLE IF NOT EXISTS invoices (id TEXT PRIMARY KEY, subscription_id TEXT, amount_paid INTEGER);
    CREATE TABLE IF NOT EXISTS events (seq INTEGER PRIMARY KEY, type TEXT, object_id TEXT);
  `);
  return db;
}
