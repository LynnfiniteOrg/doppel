// Database access for SQLite (DATABASE_PATH) or Postgres (DATABASE_URL), behind one small interface.
import { mkdirSync } from "node:fs";
import { dirname } from "node:path";
import { DatabaseSync } from "node:sqlite";
import type pg from "pg";

export type Row = Record<string, unknown>;

export interface DB {
  all(sql: string, params?: unknown[]): Promise<Row[]>;
  get(sql: string, params?: unknown[]): Promise<Row | undefined>;
  run(sql: string, params?: unknown[]): Promise<number>;
  tx<T>(fn: (db: DB) => Promise<T>): Promise<T>;
  close(): Promise<void>;
}

const schema = [
  `CREATE TABLE IF NOT EXISTS users (
    id TEXT PRIMARY KEY,
    email TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    phone TEXT,
    created_at TEXT NOT NULL
  )`,
  `CREATE TABLE IF NOT EXISTS rooms (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    price_cents INTEGER NOT NULL
  )`,
  `CREATE TABLE IF NOT EXISTS slots (
    id TEXT PRIMARY KEY,
    room_id TEXT NOT NULL REFERENCES rooms(id),
    starts_at TEXT NOT NULL,
    status TEXT NOT NULL
  )`,
  `CREATE INDEX IF NOT EXISTS slots_open ON slots (status, starts_at)`,
  `CREATE TABLE IF NOT EXISTS bookings (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id),
    slot_id TEXT NOT NULL REFERENCES slots(id),
    status TEXT NOT NULL,
    amount_cents INTEGER NOT NULL,
    payment_intent_id TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
  )`,
  `CREATE INDEX IF NOT EXISTS bookings_payment_intent ON bookings (payment_intent_id)`,
  `CREATE TABLE IF NOT EXISTS sms_messages (
    sid TEXT PRIMARY KEY,
    booking_id TEXT NOT NULL REFERENCES bookings(id),
    to_number TEXT NOT NULL,
    status TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
  )`,
];

export async function open(): Promise<DB> {
  const db = process.env.DATABASE_URL ? await openPostgres(process.env.DATABASE_URL) : openSQLite(process.env.DATABASE_PATH ?? "data/booking.db");
  for (const statement of schema) await db.run(statement);
  return db;
}

function openSQLite(path: string): DB {
  if (path !== ":memory:") mkdirSync(dirname(path), { recursive: true });
  const conn = new DatabaseSync(path);
  conn.exec("PRAGMA foreign_keys = ON");
  if (path === process.env.DOPPEL_SQLITE_PATH && process.platform !== "win32") {
    // Store the journal mode in the snapshot. Each disposable fork has a
    // private database and can checkpoint its writes at clean shutdown. On
    // Windows termination can leave an uncheckpointed journal on every fork.
    conn.exec("PRAGMA journal_mode = WAL");
    if (process.env.DOPPEL_FORK) conn.exec("PRAGMA synchronous = NORMAL");
  }
  const db: DB = {
    async all(sql, params = []) {
      return conn.prepare(sql).all(...(params as never[])) as Row[];
    },
    async get(sql, params = []) {
      return conn.prepare(sql).get(...(params as never[])) as Row | undefined;
    },
    async run(sql, params = []) {
      return Number(conn.prepare(sql).run(...(params as never[])).changes);
    },
    async tx(fn) {
      conn.exec("BEGIN");
      try {
        const result = await fn(db);
        conn.exec("COMMIT");
        return result;
      } catch (err) {
        conn.exec("ROLLBACK");
        throw err;
      }
    },
    async close() {
      conn.close();
    },
  };
  return db;
}

// Queries are written with ? placeholders; Postgres wants $1, $2, ...
function numbered(sql: string): string {
  let n = 0;
  return sql.replace(/\?/g, () => `$${++n}`);
}

async function openPostgres(url: string): Promise<DB> {
  const { default: pg } = await import("pg");
  const pool = new pg.Pool({ connectionString: url, max: 5 });
  const wrap = (q: { query: pg.Pool["query"] }): Omit<DB, "tx" | "close"> => ({
    async all(sql, params = []) {
      return (await q.query(numbered(sql), params)).rows;
    },
    async get(sql, params = []) {
      return (await q.query(numbered(sql), params)).rows[0];
    },
    async run(sql, params = []) {
      return (await q.query(numbered(sql), params)).rowCount ?? 0;
    },
  });
  return {
    ...wrap(pool),
    async tx(fn) {
      const client = await pool.connect();
      const inner: DB = { ...wrap(client as never), tx: (f) => f(inner), close: async () => {} };
      try {
        await client.query("BEGIN");
        const result = await fn(inner);
        await client.query("COMMIT");
        return result;
      } catch (err) {
        await client.query("ROLLBACK");
        throw err;
      } finally {
        client.release();
      }
    },
    async close() {
      await pool.end();
    },
  };
}
