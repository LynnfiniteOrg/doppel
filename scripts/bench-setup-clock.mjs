// Run with two prebuilt doppel binaries, e.g. node scripts/bench-setup-clock.mjs ./before ./after
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";

const binaries = process.argv.slice(2).map(file => resolve(file));
assert.equal(binaries.length, 2, "Expected paths to the original and modified binaries");
const clock = "2026-01-05T09:00:00Z";
const events = 1_000_000, iterations = 7;
const dir = mkdtempSync(join(tmpdir(), "doppel-setup-clock-"));

function prepare() {
  // Each record holds an expiration time, an account ID and a balance increment.
  const credits = Buffer.alloc(events * 16);
  const start = Date.parse(clock);
  for (let i = 0; i < events; i++) {
    credits.writeDoubleLE(start + ((i * 859 % 720) - 360) * 3600_000, i * 16);
    credits.writeUInt32LE(i * 17 % 1000, i * 16 + 8);
    credits.writeUInt32LE(i * 177 % 2399 + 1, i * 16 + 12);
  }
  writeFileSync(join(dir, "credits.bin"), credits);
  writeFileSync(join(dir, "doppel.json"), JSON.stringify({
    name: "credits", clock, clock_step: "1s",
    state: { type: "sqlite", databases: ["app.db"] },
    snapshot: { setup: [["node", "--experimental-sqlite", "--no-warnings", "setup.cjs"]], inputs: ["credits.bin"] },
    app: { command: ["node", "app.cjs"], ready: { path: "/health" } },
    scenarios: { default: { command: ["node", "--version"] } },
  }));
  writeFileSync(join(dir, "app.cjs"), `
    require("node:http").createServer((req, res) => res.end(String(Date.now()))).listen(+process.env.DOPPEL_PORT, "127.0.0.1");
  `);
  writeFileSync(join(dir, "setup.cjs"), `
    const { DatabaseSync } = require("node:sqlite");
    const credits = require("node:fs").readFileSync("credits.bin");
    const balances = new Map();
    for (let offset = 0; offset < credits.length; offset += 16) {
      if (credits.readDoubleLE(offset) <= Date.now()) continue;
      const id = credits.readUInt32LE(offset + 8);
      balances.set(id, (balances.get(id) ?? 0) + credits.readUInt32LE(offset + 12));
    }
    const db = new DatabaseSync(process.env.DOPPEL_SQLITE_PATH);
    db.exec("BEGIN; CREATE TABLE balances (id INTEGER PRIMARY KEY, credits INTEGER, at_ms INTEGER)");
    const insert = db.prepare("INSERT INTO balances VALUES (?, ?, ?)");
    for (const [id, amount] of balances) insert.run(id, amount, Date.now());
    db.exec("COMMIT");
    console.log(Date.now(), db.prepare("SELECT sum(credits) AS total FROM balances").get().total, Math.random());
    db.close();
  `);
}

function snapshot(which) {
  const args = ["--json", "--store", join(dir, String(which)), "snapshot", "base", "--replace"];
  const start = performance.now();
  const r = spawnSync(binaries[which], args, {
    cwd: dir, encoding: "utf8", timeout: 180_000, env: { ...process.env, DOPPEL_POOL_SIZE: "0" },
  });
  const ms = performance.now() - start;
  if (r.error) throw r.error;
  assert.equal(r.status, 0, r.stderr + r.stdout);
  const { path, clock_end, rows, inputs, seed } = JSON.parse(r.stdout);
  assert.equal(rows.balances, 1000);
  const log = readFileSync(join(path, "logs", "setup-0.log"), "utf8").trim();
  assert.equal(Number(log.split(" ")[0]), Date.parse(clock));
  const sha256 = createHash("sha256").update(readFileSync(join(path, "state", "app.db"))).digest("hex");
  return { ms, proof: { sha256, log, clock_end, rows, inputs, seed } };
}

try {
  prepare();
  const samples = [[], []];
  let reference;
  for (let i = 0; i <= iterations; i++) {
    for (const which of i % 2 ? [0, 1] : [1, 0]) {
      const { ms, proof } = snapshot(which);
      reference ??= proof;
      assert.deepEqual(proof, reference);
      if (i) samples[which].push(ms);
    }
  }
  const [before, after] = samples.map(times => times.toSorted((a, b) => a - b)[Math.floor(iterations / 2)]);
  console.log(JSON.stringify({
    events, median_ms: { before, after }, speedup: before / after, samples, sha256: reference.sha256,
  }, null, 2));
} finally {
  rmSync(dir, { recursive: true, force: true });
}
