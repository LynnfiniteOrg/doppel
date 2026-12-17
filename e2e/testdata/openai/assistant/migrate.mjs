import { DatabaseSync } from "node:sqlite";

const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec(`
  CREATE TABLE IF NOT EXISTS orders (id TEXT PRIMARY KEY, status TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS tickets (
    id INTEGER PRIMARY KEY, text TEXT NOT NULL, status TEXT NOT NULL, category TEXT, urgent INTEGER,
    reply TEXT, summary TEXT, title TEXT, dimensions INTEGER, tokens INTEGER
  );
  INSERT OR IGNORE INTO orders VALUES ('A-1001', 'shipped Monday');
`);
