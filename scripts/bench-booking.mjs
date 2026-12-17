// Run after go build -o bin/doppel[.exe] ./cmd/doppel and npm ci in examples/booking.
// Example: node scripts/bench-booking.mjs --iterations 9 --output results.json
// Postgres: add --config examples/booking/doppel.postgres.json (needs initdb on PATH or DOPPEL_PG_BIN).
// App startup is timed only for SQLite configs.
import { spawn, spawnSync } from "node:child_process";
import { randomUUID } from "node:crypto";
import { mkdtempSync, readFileSync, writeFileSync, unlinkSync, rmdirSync } from "node:fs";
import { tmpdir, cpus, totalmem } from "node:os";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { performance } from "node:perf_hooks";

const root = resolve(dirname(fileURLToPath(import.meta.url)), "..");
if ((process.argv.length - 2) % 2 !== 0) throw Error("every option needs a value");
const options = Object.fromEntries(Array.from({ length: (process.argv.length - 2) / 2 }, (_, i) =>
  [process.argv[2 + i * 2], process.argv[3 + i * 2]]));
const iterations = Number(options["--iterations"] ?? 9);
if (!Number.isInteger(iterations) || iterations < 1 || iterations > 100) throw Error("--iterations must be 1–100");
for (const key of Object.keys(options)) {
  if (!["--iterations", "--binary", "--app", "--config", "--output"].includes(key) || options[key] === undefined) throw Error("unknown or incomplete option: " + key);
}
const binary = resolve(options["--binary"] ?? join(root, "bin", process.platform === "win32" ? "doppel.exe" : "doppel"));
const app = resolve(options["--app"] ?? join(root, "examples", "booking"));
const configPath = resolve(options["--config"] ?? join(app, "doppel.json"));
const config = JSON.parse(readFileSync(configPath, "utf8"));
const sqlite = config.state?.type === "sqlite";
const store = mkdtempSync(join(tmpdir(), "doppel-bench-"));
const samples = [];

function cli(args) {
  const start = performance.now();
  const result = spawnSync(binary, [...args, "--config", configPath, "--store", store, "--json"], { encoding: "utf8", timeout: 120_000 });
  if (result.status !== 0) throw Error(args.join(" ") + ": " + result.stdout + result.stderr + (result.error ?? ""));
  return { ms: performance.now() - start, data: JSON.parse(result.stdout) };
}

// Time spawn -> the app's actual listening callback, independent of doppel's readiness polling.
// Use the same shim, fixed clock, seed, database and command as a normal native run. No requests
// are sent and all provider endpoints point at loopback, so this cannot contact real services.
async function startup() {
  const dir = process.platform === "win32" ? null : mkdtempSync(join("/tmp", "doppel-bench-"));
  const socket = dir ? join(dir, "app.sock") : `\\\\.\\pipe\\doppel-bench-${randomUUID()}`;
  const env = { ...process.env, DATABASE_URL: "", DATABASE_PATH: join(store, "snapshots/base/state/booking.db"),
    BOOKING_FILES_DIR: join(store, "snapshots/base/files"), PORT: "34567", DOPPEL_PORT: "34567", DOPPEL_APP_SOCKET: socket,
    DOPPEL_CLOCK: config.clock ?? "2026-01-05T09:00:00Z", DOPPEL_SEED: (config.seed ?? "doppel") + "/bench",
    STRIPE_API_BASE: "http://127.0.0.1:1", RESEND_BASE_URL: "http://127.0.0.1:1", TWILIO_API_BASE: "http://127.0.0.1:1",
    S3_ENDPOINT: "http://127.0.0.1:1", AWS_ACCESS_KEY_ID: "doppel", AWS_SECRET_ACCESS_KEY: "doppel-secret" };
  let child;
  try {
    return await new Promise((done, fail) => {
      const start = performance.now();
      child = spawn(process.execPath, ["--require", join(root, "internal/shim/node.cjs"), ...config.app.command.slice(1)],
        { cwd: app, env, stdio: ["ignore", "pipe", "pipe"] });
      let output = "", errors = "", elapsed;
      const timeout = setTimeout(() => { child.kill(); fail(Error("app startup timed out: " + errors)); }, 30_000);
      child.stderr.on("data", data => { errors += data; });
      child.stdout.on("data", data => {
        output += data;
        if (elapsed === undefined && output.includes("booking listening")) {
          elapsed = performance.now() - start;
          child.kill();
        }
      });
      child.on("error", err => { clearTimeout(timeout); fail(err); });
      child.on("exit", () => {
        clearTimeout(timeout);
        if (elapsed === undefined) fail(Error("app exited before listening: " + errors));
        else done(elapsed);
      });
    });
  } finally {
    if (dir) {
      try { unlinkSync(socket); } catch (e) { if (e.code !== "ENOENT") throw e; }
      rmdirSync(dir);
    }
  }
}

// Retain the first iteration separately, then measure repeated fresh app processes. These
// are warm-filesystem measurements, with a fresh store, not repeated use of a running server.
let first;
for (let i = -1; i < iterations; i++) {
  const sample = {};
  let result = cli(["snapshot", "base", "--replace"]);
  sample.snapshot = result.ms;
  sample.snapshot_internal = result.data.duration_ms;
  if (sqlite) sample.startup = await startup();
  sample.fork = cli(["fork", "base", `a${i + 1}`]).ms;
  cli(["fork", "base", `b${i + 1}`]);
  result = cli(["run", `a${i + 1}`]);
  sample.run = result.ms;
  sample.run_internal = result.data.duration_ms;
  cli(["run", `b${i + 1}`]);
  result = cli(["diff", `a${i + 1}`, `b${i + 1}`]);
  sample.diff = result.ms;
  if (!result.data.equal) throw Error("same-code diff was not empty");
  result = cli(["check", "--code", app]);
  sample.check = result.ms;
  if (result.data.changed) throw Error("same-code check reported changes");
  if (i === -1) first = sample;
  else samples.push(sample);
  process.stderr.write(`iteration ${i + 1}/${iterations}: ${sqlite ? `startup ${sample.startup.toFixed(1)} ms, ` : ""}check ${sample.check.toFixed(1)} ms\n`);
}
const median = values => [...values].sort((a, b) => a - b)[Math.floor(values.length / 2)];
const result = { measured_at: new Date().toISOString(), node: process.version, platform: process.platform,
  cpu: cpus()[0]?.model, logical_cpus: cpus().length, memory_bytes: totalmem(), iterations,
  // Paths relative to the repository, so results can be committed without this machine's layout.
  binary: relative(root, binary).replaceAll("\\", "/"), app: relative(root, app).replaceAll("\\", "/"),
  config: relative(root, configPath).replaceAll("\\", "/"), state: config.state?.type,
  node_options: process.env.NODE_OPTIONS ?? "", node_compile_cache: process.env.NODE_COMPILE_CACHE ?? "",
  medians_ms: Object.fromEntries(Object.keys(samples[0]).map(key => [key, median(samples.map(sample => sample[key]))])), first_iteration: first, samples };
const json = JSON.stringify(result, null, 2) + "\n";
if (options["--output"]) writeFileSync(resolve(options["--output"]), json);
process.stdout.write(json);
