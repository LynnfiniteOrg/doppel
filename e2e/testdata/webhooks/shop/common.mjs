// What the shop fixture's seed and server share: the database, which holds the webhook targets the
// shop's users configured.
import { DatabaseSync } from "node:sqlite";

export function openDb() {
  const db = new DatabaseSync(process.env.DATABASE_PATH);
  db.exec(`
    CREATE TABLE IF NOT EXISTS hooks (id INTEGER PRIMARY KEY, url TEXT NOT NULL, encoding TEXT NOT NULL);
    CREATE TABLE IF NOT EXISTS orders (id INTEGER PRIMARY KEY, item TEXT NOT NULL, quantity INTEGER NOT NULL);
    CREATE TABLE IF NOT EXISTS deliveries (id INTEGER PRIMARY KEY, hook INTEGER, order_id INTEGER, attempts INTEGER, status INTEGER);
  `);
  return db;
}
