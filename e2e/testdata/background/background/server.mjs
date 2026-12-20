// POST /publish answers at once, then draws 50 ids and saves the last. BACKGROUND_ORDER
// selects whether those draws run before either item or after both items have been saved.
// GET /done answers once the background work has been saved, so the scenario can wait for it. The
// app log says how many items came before the background work finished.
//   node server.mjs setup   create the table
import { createServer } from "node:http";
import { randomUUID } from "node:crypto";
import { DatabaseSync } from "node:sqlite";

const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec("CREATE TABLE IF NOT EXISTS draws (source TEXT PRIMARY KEY, value TEXT)");
if (process.argv[2] === "setup") process.exit(0);
const save = db.prepare("INSERT INTO draws (source, value) VALUES (?, ?)");
const bothItems = Promise.withResolvers();
let items = 0;
const done = Promise.withResolvers();

createServer((req, res) => {
  if (req.url === "/health") return res.end("ok");
  if (req.method === "POST" && req.url === "/publish") {
    res.end("published");
    const work = () => {
      let id;
      for (let i = 0; i < 50; i++) id = randomUUID();
      save.run("background", id);
      console.error(`background work finished after ${items} items`);
      done.resolve();
    };
    // Register the continuation in /publish so it retains that request's random stream.
    if (process.env.BACKGROUND_ORDER === "late") bothItems.promise.then(() => setTimeout(work, 0));
    else work();
    return;
  }
  if (req.method === "POST" && req.url === "/item") {
    const id = randomUUID();
    save.run(`item-${++items}`, id);
    if (items === 2) bothItems.resolve();
    res.setHeader("Content-Type", "application/json");
    return res.end(JSON.stringify({ id }));
  }
  if (req.url === "/done") return done.promise.then(() => res.end("done"));
  res.statusCode = 404;
  res.end();
}).listen(Number(process.env.PORT), "127.0.0.1");
