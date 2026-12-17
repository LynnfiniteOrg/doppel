// The shop's users configured two webhook targets under doppel's sink before the snapshot: a JSON
// one and a form-encoded one. They are stored in the database, as apps store them, and reach the
// sink in every fork because its address is the same everywhere.
import { openDb } from "./common.mjs";

const db = openDb();
const base = process.env.WEBHOOK_BASE;
const add = db.prepare("INSERT INTO hooks (url, encoding) VALUES (?, ?)");
add.run(`${base}/acme/orders?source=shop`, "json");
add.run(`${base}/legacy/notify`, "form");
db.close();
