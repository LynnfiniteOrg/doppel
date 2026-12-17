// What the notifier fixture's seed and server share: the database.
import { DatabaseSync } from "node:sqlite";

export function openDb() {
  const db = new DatabaseSync(process.env.DATABASE_PATH);
  db.exec(`
    CREATE TABLE IF NOT EXISTS installs (team_id TEXT PRIMARY KEY, bot_token TEXT NOT NULL, bot_user TEXT, channel_id TEXT, webhook_url TEXT);
    CREATE TABLE IF NOT EXISTS deploys (id INTEGER PRIMARY KEY, service TEXT, version TEXT, channel TEXT, ts TEXT);
  `);
  return db;
}
