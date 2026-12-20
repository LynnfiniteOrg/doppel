// Run npm ci in examples/booking first. Each pair uses one disposable snapshot.
// node scripts/bench-history.mjs --scale 64 --iterations 5 ./before ./after
// node scripts/bench-history.mjs --postgres --iterations 5 ./before ./after
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { cpSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { parseArgs } from "node:util";

const { values, positionals } = parseArgs({
  allowPositionals: true,
  options: { scale: { type: "string" }, iterations: { type: "string", default: "5" },
    postgres: { type: "boolean" }, pool: { type: "boolean" }, "store-parent": { type: "string" } },
});
assert.equal(positionals.length, 2, "provide paths to both the original and candidate doppel binaries");
const [before, after] = positionals.map(p => resolve(p));
const iterations = Number(values.iterations);
const scale = Number(values.scale ?? (values.postgres ? 1 : 20));
assert.ok(Number.isSafeInteger(scale) && scale > 0, "--scale must be a positive integer");
assert.ok(Number.isSafeInteger(iterations) && iterations > 0, "--iterations must be a positive integer");
const poolSize = values.pool ? 4 * (iterations + 1) : 0;
assert.ok(poolSize <= 64, "--pool supports up to 15 measured pairs plus the warmup");
const config = values.postgres ? "doppel.postgres.json" : "doppel.json";
const example = resolve(import.meta.dirname, "../examples/booking");
const dir = mkdtempSync(join(resolve(values["store-parent"] ?? tmpdir()), "doppel-bench-history-"));
const app = join(dir, "app"), branch = join(dir, "branch"), store = join(dir, "store");

function prepare(path) {
  mkdirSync(path);
  for (const name of [config, "package.json", "package-lock.json", "build-providers.mjs", "src", "scenario.ts", "scenario-double-booking.ts"]) {
    cpSync(join(example, name), join(path, name), { recursive: true });
  }
  symlinkSync(join(example, "node_modules"), join(path, "node_modules"), "junction");
  if (existsSync(join(example, ".providers"))) {
    symlinkSync(join(example, ".providers"), join(path, ".providers"), "junction");
  }
  // Engine comparisons use the same scenario scheduling on both builds,
  // including releases which predate start_early.
  const common = JSON.parse(readFileSync(join(path, config), "utf8"));
  for (const step of Object.values(common.scenarios)) delete step.start_early;
  writeFileSync(join(path, config), JSON.stringify(common));
  const seed = join(path, "src/seed.ts");
  const body = readFileSync(seed, "utf8");
  const original = "rooms: 12, days: 75, hoursPerDay: 10, users: 2000, bookings: 5000";
  assert.ok(body.includes(original), "unexpected example seed");
  writeFileSync(seed, body.replace(original,
    `rooms: ${12 * scale}, days: 75, hoursPerDay: 10, users: ${2000 * scale}, bookings: ${5000 * scale}`));
}

function run(binary, args, status = 0) {
  const t = performance.now();
  const result = spawnSync(binary, [...args, "--json", "--store", store, "--config", config], {
    cwd: app, encoding: "utf8", timeout: 900_000, maxBuffer: 16 << 20,
  });
  const elapsed = performance.now() - t;
  if (result.error) throw result.error;
  assert.equal(result.status, status, result.stderr + result.stdout);
  return { ms: elapsed, data: JSON.parse(result.stdout) };
}

function validate(data, changed) {
  assert.equal(data.snapshot_built, false);
  assert.equal(data.stale, false);
  assert.equal(data.changed, changed);
  for (const side of [data.base, data.branch]) {
    assert.ok(side.ok && !side.blocked_hosts.length && side.coverage.tables_observed && !side.coverage.incomplete);
    assert.ok(side.calls.stripe && side.calls.mail && side.calls.app);
  }
  assert.equal(data.diff.equal, !changed);
  if (changed) assert.ok(data.diff.database.some(d => d.table === "slots"), "missed unreleased slot");
}

function median(samples) {
  const v = [...samples].sort((a, b) => a - b);
  return (v[Math.floor(v.length / 2)] + v[Math.ceil(v.length / 2) - 1]) / 2;
}

function measure(args, verify) {
  const samples = { before: [], after: [] };
  const binaries = { before, after };
  for (let i = 0; i <= iterations; i++) {
    for (const version of i % 2 ? ["after", "before"] : ["before", "after"]) {
      const { ms, data } = run(binaries[version], args);
      verify(data);
      if (i) samples[version].push(ms);
    }
    console.error(args[0], i ? `${i}/${iterations}` : "warmup");
  }
  const before_ms = median(samples.before), after_ms = median(samples.after);
  return { before_ms, after_ms, speedup: before_ms / after_ms, samples_ms: samples };
}

try {
  prepare(app);
  prepare(branch);
  const path = join(branch, "src/server.ts");
  const source = readFileSync(path, "utf8");
  const release = `await tx.run("UPDATE slots SET status = 'open' WHERE id = ?", [booking.slot_id]);`;
  assert.equal(source.split(release).length, 2);
  writeFileSync(path, source.replace(release, ""));
  const { data: snapshot } = run(before, ["snapshot", "base"]);
  const rows = Object.values(snapshot.rows).reduce((sum, value) => sum + value, 0);
  assert.equal(rows, 16012 * scale);
  const args = ["check", "--control=off", "--code", "."];
  const { data: kept } = run(after, [...args, "--keep"]);
  validate(kept, false);
  // Both builds draw two fresh forks per check from the same pool.
  let pool;
  if (poolSize) {
    const { data, ms } = run(after, ["pool", "warm", "--size", String(poolSize)]);
    assert.equal(data.created, poolSize);
    assert.equal(data.ready, poolSize);
    pool = { forks: data.ready, method: data.method, disk_bytes: data.disk_bytes, preparation_ms: ms };
  }
  const check = measure(args, data => {
    validate(data, false);
    assert.equal(data.cost.pooled_forks ?? 0, poolSize ? 2 : 0);
    for (const side of ["base", "branch"]) {
      assert.deepEqual(data[side].coverage, kept[side].coverage);
      assert.deepEqual(data[side].calls, kept[side].calls);
    }
  });
  // Read the same candidate-created forks in both builds, including history writes.
  let reference;
  const diff = measure(["diff", ...kept.scenarios[0].forks], data => {
    assert.ok(data.equal);
    reference ??= data;
    assert.deepEqual(data, reference);
  });
  for (const binary of [before, after]) {
    const { data } = run(binary, ["check", "--control=off", "--code", branch], 1);
    validate(data, true);
  }
  console.log(JSON.stringify({ node: process.version, platform: process.platform, config, scale, rows, iterations,
    pool, check, diff, detected_unreleased_slot: true }, null, 2));
} finally {
  rmSync(dir, { recursive: true, force: true, maxRetries: 3 });
}
