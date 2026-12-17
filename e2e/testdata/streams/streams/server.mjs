// An app that, for each POST /ids, draws ids itself, in a worker thread and in a child program,
// and saves all three.
import { createServer } from "node:http";
import { execFile } from "node:child_process";
import { Worker } from "node:worker_threads";
import { fileURLToPath } from "node:url";
import { draw, save } from "./ids.mjs";

const ids = fileURLToPath(new URL("./ids.mjs", import.meta.url));
let requests = 0;

const inWorker = (source) => new Promise((resolve, reject) => {
  const w = new Worker(`import("${new URL("./ids.mjs", import.meta.url)}").then((m) => require("node:worker_threads").parentPort.postMessage(m.draw(${JSON.stringify(source)})))`, { eval: true });
  w.once("message", resolve);
  w.once("error", reject);
});

const inChild = (source) => new Promise((resolve, reject) => {
  execFile(process.execPath, ["--experimental-sqlite", "--no-warnings", ids, "--print", source], (err, stdout) =>
    err ? reject(err) : resolve(JSON.parse(stdout)));
});

createServer(async (req, res) => {
  if (req.url === "/health") return res.end("ok");
  if (req.method !== "POST" || req.url !== "/ids") {
    res.statusCode = 404;
    return res.end();
  }
  const n = ++requests;
  try {
    const rows = [draw(`app-${n}`), await inWorker(`app-worker-${n}`), await inChild(`app-child-${n}`)];
    save(rows);
    res.setHeader("Content-Type", "application/json");
    res.end(JSON.stringify(rows));
  } catch (err) {
    res.statusCode = 500;
    res.end(String(err.stack));
  }
}).listen(Number(process.env.PORT), "127.0.0.1");
