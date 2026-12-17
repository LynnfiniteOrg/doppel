// The sign-in fixture's database: users keyed by issuer and subject, as the spec recommends,
// sessions holding their tokens (the ID token too, for logout), and logins in flight.
import { DatabaseSync } from "node:sqlite";

export function openDb() {
  const db = new DatabaseSync(process.env.DATABASE_PATH);
  db.exec(`
    CREATE TABLE IF NOT EXISTS users (
      id INTEGER PRIMARY KEY, iss TEXT NOT NULL, sub TEXT NOT NULL, email TEXT, name TEXT, groups_ TEXT, UNIQUE (iss, sub)
    );
    CREATE TABLE IF NOT EXISTS sessions (
      id TEXT PRIMARY KEY, user_id INTEGER, access_token TEXT, refresh_token TEXT, id_token TEXT, scope TEXT, expires_at INTEGER
    );
    CREATE TABLE IF NOT EXISTS logins (state TEXT PRIMARY KEY, nonce TEXT, verifier TEXT);
  `);
  return db;
}
