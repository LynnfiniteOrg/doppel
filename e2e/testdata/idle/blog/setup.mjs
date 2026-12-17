// The blog's one table: posts, and how the webhook announcing each one went.
import { DatabaseSync } from "node:sqlite";

const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec(`CREATE TABLE IF NOT EXISTS posts (
  id INTEGER PRIMARY KEY, title TEXT NOT NULL, delivered_status INTEGER, delivered_at TEXT
)`);
db.close();
