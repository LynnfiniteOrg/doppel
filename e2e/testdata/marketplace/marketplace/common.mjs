// What the marketplace fixture's seed and server share: the database and the official Stripe SDK,
// built with no host option: its calls go to api.stripe.com, which doppel routes to its fake.
import Stripe from "stripe";
import { DatabaseSync } from "node:sqlite";

export const stripe = new Stripe(process.env.STRIPE_SECRET_KEY);

export function openDb() {
  const db = new DatabaseSync(process.env.DATABASE_PATH);
  db.exec(`
    CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT);
    CREATE TABLE IF NOT EXISTS sellers (id INTEGER PRIMARY KEY, name TEXT, account_id TEXT, charges_enabled INTEGER);
    CREATE TABLE IF NOT EXISTS orders (
      id INTEGER PRIMARY KEY, seller_id INTEGER, item TEXT, amount INTEGER, fee INTEGER, session_id TEXT,
      status TEXT, transfer_id TEXT
    );
    CREATE TABLE IF NOT EXISTS events (seq INTEGER PRIMARY KEY, endpoint TEXT, type TEXT, account TEXT, object_id TEXT);
  `);
  return db;
}
