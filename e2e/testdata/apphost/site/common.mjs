// The site fixture's database: its settings (its own public URL among them), staff sessions, and
// dashboard visits.
import { DatabaseSync } from "node:sqlite";

export function openDb() {
  const db = new DatabaseSync(process.env.DATABASE_PATH);
  db.exec(`
    CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
    CREATE TABLE IF NOT EXISTS sessions (id INTEGER PRIMARY KEY, name TEXT NOT NULL);
    CREATE TABLE IF NOT EXISTS visits (
      id INTEGER PRIMARY KEY, session_id INTEGER, favicon TEXT, title TEXT, via_http TEXT, go_status INTEGER
    );
  `);
  return db;
}
