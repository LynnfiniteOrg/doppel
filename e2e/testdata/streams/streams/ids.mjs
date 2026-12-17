// What every program of the streams fixture does: draw ids the ways apps do, and save them with the
// process id, as BSON ObjectIds and Message-IDs carry it.
//   node ids.mjs setup     create the table
//   node ids.mjs <source>  draw ids and save them as <source>
//   node ids.mjs --print <source>  draw ids and print them as JSON instead
import { randomBytes, randomUUID } from "node:crypto";
import { DatabaseSync } from "node:sqlite";

export function draw(source) {
  return { source, uuid: randomUUID(), bytes: randomBytes(8).toString("hex"), math: Math.random().toString(36).slice(2), pid: process.pid };
}

export function save(rows) {
  const db = new DatabaseSync(process.env.DATABASE_PATH);
  db.exec("CREATE TABLE IF NOT EXISTS ids (seq INTEGER PRIMARY KEY, source TEXT, uuid TEXT, bytes TEXT, math TEXT, pid INTEGER)");
  const insert = db.prepare("INSERT INTO ids (source, uuid, bytes, math, pid) VALUES (?, ?, ?, ?, ?)");
  for (const r of rows) insert.run(r.source, r.uuid, r.bytes, r.math, r.pid);
  db.close();
}

if (process.argv[1]?.endsWith("ids.mjs")) {
  const [first, second] = process.argv.slice(2);
  if (first === "setup") save([]);
  else if (first === "--print") console.log(JSON.stringify(draw(second)));
  else save([draw(first)]);
}
