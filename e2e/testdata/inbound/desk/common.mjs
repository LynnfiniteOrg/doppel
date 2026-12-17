// What the desk fixture's server shares: the database. A ticket is the email the desk sent; a
// reply is an inbound email threaded onto it.
import { DatabaseSync } from "node:sqlite";

export function openDb() {
  const db = new DatabaseSync(process.env.DATABASE_PATH);
  db.exec(`
    CREATE TABLE IF NOT EXISTS tickets (id INTEGER PRIMARY KEY, email TEXT NOT NULL, subject TEXT NOT NULL, token TEXT NOT NULL, message_id TEXT NOT NULL);
    CREATE TABLE IF NOT EXISTS replies (id INTEGER PRIMARY KEY, ticket_id INTEGER NOT NULL, sender TEXT NOT NULL, subject TEXT NOT NULL, body TEXT NOT NULL, in_reply_to TEXT NOT NULL, host TEXT NOT NULL);
  `);
  return db;
}
