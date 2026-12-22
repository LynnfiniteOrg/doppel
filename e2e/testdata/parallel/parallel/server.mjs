// Two requests that arrive together. The one named by LAST waits until the other is answered, so a
// test chooses which finishes first instead of relying on luck.
import { createServer } from "node:http";
import { DatabaseSync } from "node:sqlite";

const LAST = "/styles.css";
const BODY = "body {}";

new DatabaseSync(process.env.DATABASE_PATH).exec("CREATE TABLE IF NOT EXISTS unused (id INTEGER PRIMARY KEY)");
let release;
const otherAnswered = new Promise((resolve) => (release = resolve));

createServer(async (req, res) => {
  const together = req.headers["x-together"];
  if (together && req.url === LAST) await otherAnswered;
  res.writeHead(200, { "Content-Type": "text/plain" });
  res.end(req.url === "/styles.css" ? BODY : req.url);
  if (together && req.url !== LAST) setTimeout(release, 50);
}).listen(Number(process.env.PORT), "127.0.0.1");
