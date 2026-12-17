// An app that leaks where a dependency is installed: GET /where answers with the absolute path
// Node resolves the pg package to, as a stack trace through a dependency would show it.
import { createServer } from "node:http";
import { createRequire } from "node:module";
import { DatabaseSync } from "node:sqlite";

const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec("CREATE TABLE IF NOT EXISTS visits (id INTEGER PRIMARY KEY)");
const where = createRequire(import.meta.url).resolve("pg");

createServer((req, res) => {
  if (req.url === "/health") return res.end("ok");
  if (req.url === "/where") {
    db.prepare("INSERT INTO visits DEFAULT VALUES").run();
    res.setHeader("Content-Type", "application/json");
    return res.end(JSON.stringify({ pg: where }));
  }
  res.statusCode = 404;
  res.end();
}).listen(Number(process.env.PORT), "127.0.0.1");
