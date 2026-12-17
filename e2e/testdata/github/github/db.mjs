// The sign-in fixture's database: users keyed by their GitHub id (with their profile link),
// sessions holding their access tokens, and logins in flight.
import { DatabaseSync } from "node:sqlite";

export function openDb() {
  const db = new DatabaseSync(process.env.DATABASE_PATH);
  db.exec(`
    CREATE TABLE IF NOT EXISTS users (
      id INTEGER PRIMARY KEY, github_id INTEGER UNIQUE NOT NULL, login TEXT, name TEXT, email TEXT, orgs TEXT, teams TEXT, profile_url TEXT
    );
    CREATE TABLE IF NOT EXISTS sessions (id TEXT PRIMARY KEY, user_id INTEGER, access_token TEXT, scope TEXT);
    CREATE TABLE IF NOT EXISTS logins (state TEXT PRIMARY KEY, verifier TEXT);
  `);
  return db;
}
