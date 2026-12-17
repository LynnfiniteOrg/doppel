import { DatabaseSync } from "node:sqlite";

const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec(`
  CREATE TABLE IF NOT EXISTS flights (code TEXT PRIMARY KEY, destination TEXT NOT NULL, departs TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS trips (
    id INTEGER PRIMARY KEY, request TEXT NOT NULL, destination TEXT, nights INTEGER, plan TEXT,
    summary TEXT, input_tokens INTEGER, attempts INTEGER
  );
  INSERT OR IGNORE INTO flights VALUES ('TP1351', 'LIS', 'Friday 08:05');
`);
