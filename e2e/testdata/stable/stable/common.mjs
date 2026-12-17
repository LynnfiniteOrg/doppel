// What the stable-address fixture's migration and server share: the database of webhook targets
// and the deliveries made to them.
import { DatabaseSync } from "node:sqlite";

export function openDb() {
  const db = new DatabaseSync(process.env.DATABASE_PATH);
  db.exec(`
    CREATE TABLE IF NOT EXISTS targets (id INTEGER PRIMARY KEY, url TEXT NOT NULL, source TEXT NOT NULL);
    CREATE TABLE IF NOT EXISTS deliveries (
      id INTEGER PRIMARY KEY, target_id INTEGER, event TEXT, via TEXT, status INTEGER, host TEXT, n INTEGER, self TEXT
    );
  `);
  return db;
}
