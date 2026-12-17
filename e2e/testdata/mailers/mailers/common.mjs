// What the mailers fixture's seed and server share: the database.
import { DatabaseSync } from "node:sqlite";

export function openDb() {
  const db = new DatabaseSync(process.env.DATABASE_PATH);
  db.exec(`
    CREATE TABLE IF NOT EXISTS users (id INTEGER PRIMARY KEY, email TEXT NOT NULL, name TEXT NOT NULL);
    CREATE TABLE IF NOT EXISTS sent (id INTEGER PRIMARY KEY, kind TEXT NOT NULL, provider_id TEXT);
    CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
    CREATE TABLE IF NOT EXISTS deliveries (id INTEGER PRIMARY KEY, recipient TEXT NOT NULL, event TEXT NOT NULL, message_id TEXT);
  `);
  return db;
}
