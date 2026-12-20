// Snapshot setup, run after Ghost's own migrator (knex-migrator init) has created the database and
// before Ghost boots.
//
// 1. Ghost's content directory (themes, images, settings) lives in DOPPEL_FILES_DIR so doppel
//    snapshots and forks it with the database. Ghost ships its default theme in ./content.
// 2. Settings Ghost only reads when it boots. Ghost reconfigures Stripe after its keys change
//    through a lodash debounce, which measures elapsed time with Date.now(); under doppel's fixed
//    clock no time passes, so it never fires. Stored before the first boot,
//    the keys are read at boot like any configured site's.
import { cpSync } from "node:fs";
import { join } from "node:path";
import Database from "better-sqlite3";

const content = join(process.env.DOPPEL_FILES_DIR, "content");
cpSync(join("content", "themes"), join(content, "themes"), { recursive: true });

const settings = [
  ["members", "stripe_secret_key", process.env.GHOST_STRIPE_SECRET_KEY, "string"],
  ["members", "stripe_publishable_key", process.env.GHOST_STRIPE_PUBLISHABLE_KEY, "string"],
];
const db = new Database(process.env.DOPPEL_SQLITE_PATH, { fileMustExist: true });
// WAL persists across connections. Each fork gets its own database, so
// Ghost can append its many small transactions to a local log.
db.pragma("journal_mode = WAL");
const now = new Date().toISOString().replace("T", " ").slice(0, 19);
const insert = db.prepare(
  "insert into settings (id, `group`, key, value, type, flags, created_at, updated_at) values (?, ?, ?, ?, ?, null, ?, ?)",
);
settings.forEach(([group, key, value, type], i) => {
  insert.run(String(i + 1).padStart(24, "0"), group, key, value, type, now, now);
});
db.close();
