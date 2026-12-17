// An app that does work after it has responded. POST /publish answers at once, then, after
// BACKGROUND_DELAY_MS (read from the environment doppel runs in, so two forks of the same code can
// differ only in timing; negative: at once), draws 50 ids and saves the last. POST /item draws an id and saves it.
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
const delay = Number(process.env.BACKGROUND_DELAY_MS ?? 0);
let items = 0;
let finished;
const done = new Promise((resolve) => (finished = resolve));

createServer((req, res) => {
  if (req.url === "/health") return res.end("ok");
  if (req.method === "POST" && req.url === "/publish") {
    res.end("published");
    const work = () => {
      let id;
      for (let i = 0; i < 50; i++) id = randomUUID();
      save.run("background", id);
      console.error(`background work finished after ${items} items`);
      finished();
    };
    // A negative delay does the work at once, after the response, before any other request.
    if (delay < 0) work();
    else setTimeout(work, delay);
    return;
  }
  if (req.method === "POST" && req.url === "/item") {
    const id = randomUUID();
    save.run(`item-${++items}`, id);
    res.setHeader("Content-Type", "application/json");
    return res.end(JSON.stringify({ id }));
  }
  if (req.url === "/done") return done.then(() => res.end("done"));
  res.statusCode = 404;
  res.end();
}).listen(Number(process.env.PORT), "127.0.0.1");
