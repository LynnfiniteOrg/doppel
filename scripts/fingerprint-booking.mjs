// Fingerprint what the booking demo does in both scenarios: complete database rows, file hashes,
// fake-service state and normalized calls. A change that only makes doppel faster must leave the
// fingerprint unchanged.
//
//   node scripts/fingerprint-booking.mjs BINARY OUTPUT            write a fingerprint
//   node scripts/fingerprint-booking.mjs BINARY OUTPUT BASELINE   also compare with a saved one;
//                                                                 exits 1 and names what differs
//
// Run it from the repository root, with the demo's dependencies installed.
//
// FINGERPRINT_CONFIG names another config in examples/booking than doppel.json. FINGERPRINT_RAW
// names a file to write what was fingerprinted to, unhashed, with the text of every file and fake
// state file, for scripts/compare-booking-streams.mjs.
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync, mkdtempSync, readdirSync, rmSync } from "node:fs";
import { join, resolve, relative } from "node:path";
import { tmpdir } from "node:os";
import { DatabaseSync } from "node:sqlite";

const [binary, output, baseline] = process.argv.slice(2);
if (!binary || !output) throw Error("usage: fingerprint-booking.mjs BINARY OUTPUT [BASELINE]");
const app = resolve("examples/booking");
const store = mkdtempSync(join(tmpdir(), "doppel-fingerprint-"));
const hash = value => createHash("sha256").update(typeof value === "string" ? value : JSON.stringify(value)).digest("hex");
function cli(args) {
  const result = spawnSync(resolve(binary), [...args, "--config", join(app, process.env.FINGERPRINT_CONFIG || "doppel.json"),
    "--store", store, "--json"], { encoding: "utf8", timeout: 120_000 });
  if (result.status !== 0) throw Error(result.stdout + result.stderr + (result.error ?? ""));
  return JSON.parse(result.stdout);
}
function tree(directory) {
  return Object.fromEntries(readdirSync(directory, { recursive: true, withFileTypes: true })
    .filter(entry => entry.isFile()).map(entry => {
      const path = join(entry.parentPath, entry.name);
      contents[relative(store, path).replaceAll("\\", "/")] = readFileSync(path, "utf8");
      return [relative(directory, path).replaceAll("\\", "/"), hash(readFileSync(path))];
    }).sort(([a], [b]) => a.localeCompare(b)));
}

const behavior = {};
const contents = {};
try {
  cli(["snapshot"]);
  for (const name of ["default", "double-booking"]) {
    cli(["fork", "base", name]);
    const run = cli(["run", name, "--scenario", name]);
    const directory = join(store, "forks", name);
    const db = new DatabaseSync(join(directory, "state/booking.db"));
    let tables;
    try {
      tables = Object.fromEntries(db.prepare("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name").all()
        .map(({ name: table }) => [table, db.prepare('SELECT * FROM "' + table.replaceAll('"', '""') + '"').all()
          .map(row => JSON.stringify(row)).sort()]));
    } finally {
      db.close();
    }
    // Transport details and completion order stay out: they vary with scheduling, not behavior.
    const calls = readFileSync(join(run.dir, "calls.jsonl"), "utf8").trim().split("\n").map(line => {
      const call = JSON.parse(line);
      delete call.traffic;
      delete call.seq;
      return JSON.stringify(call);
    }).sort();
    behavior[name] = { ok: run.ok, exit_code: run.exit_code, counts: run.calls, tables, calls,
      files: tree(join(directory, "files")), fakes: tree(join(directory, "fakes")) };
  }
} finally {
  rmSync(store, { recursive: true, force: true });
}

if (process.env.FINGERPRINT_RAW) writeFileSync(process.env.FINGERPRINT_RAW, JSON.stringify({ behavior, contents }));

// The committed form: a hash of each part, so a mismatch says which part changed.
const scenarios = Object.fromEntries(Object.entries(behavior).map(([name, b]) => [name, {
  ok: b.ok, exit_code: b.exit_code, calls: b.counts,
  table_rows: Object.fromEntries(Object.entries(b.tables).map(([table, rows]) => [table, rows.length])),
  components_sha256: Object.fromEntries(Object.entries(b).map(([part, value]) => [part, hash(value)])),
}]));
const result = { behavior_fingerprint: hash(behavior), scenarios };
writeFileSync(output, JSON.stringify(result, null, 2) + "\n");
console.log(result.behavior_fingerprint);

if (baseline) {
  const want = JSON.parse(readFileSync(baseline, "utf8"));
  if (want.behavior_fingerprint === result.behavior_fingerprint) {
    console.log("matches", baseline);
  } else {
    for (const [name, s] of Object.entries(result.scenarios)) {
      for (const [part, digest] of Object.entries(s.components_sha256)) {
        if (want.scenarios?.[name]?.components_sha256?.[part] !== digest) console.log(`differs: ${name} ${part}`);
      }
    }
    process.exit(1);
  }
}
