// Times doppel on Ghost (examples/public/ghost). Run it with the Node Ghost uses (22.23.5+ or
// 24.22.3+), after go build -o bin/doppel[.exe] ./cmd/doppel and node examples/public/ghost/get-ghost.mjs <dir>:
//   node scripts/bench-ghost.mjs --app <dir> --iterations 9 --parallel 6 --output results.json
// Everything runs offline against doppel's fakes; the startup baseline below blocks every
// connection that leaves the machine.
import { spawn, spawnSync } from "node:child_process";
import { cpSync, mkdtempSync, readFileSync, readdirSync, statSync, writeFileSync } from "node:fs";
import { createServer } from "node:net";
import { cpus, tmpdir, totalmem } from "node:os";
import { delimiter, dirname, join, relative, resolve } from "node:path";
import { performance } from "node:perf_hooks";
import { fileURLToPath } from "node:url";

const root = resolve(dirname(fileURLToPath(import.meta.url)), "..");
if ((process.argv.length - 2) % 2 !== 0) throw Error("every option needs a value");
const options = Object.fromEntries(Array.from({ length: (process.argv.length - 2) / 2 }, (_, i) => [process.argv[2 + i * 2], process.argv[3 + i * 2]]));
for (const key of Object.keys(options)) {
  if (!["--iterations", "--binary", "--app", "--output", "--compare-binary", "--parallel"].includes(key)) throw Error("unknown option: " + key);
}
const iterations = Number(options["--iterations"] ?? 9);
if (!Number.isInteger(iterations) || iterations < 1 || iterations > 100) throw Error("--iterations must be 1–100");
const parallel = options["--parallel"] === undefined ? undefined : Number(options["--parallel"]);
if (parallel !== undefined && (!Number.isSafeInteger(parallel) || parallel < 1)) throw Error("--parallel must be a positive integer");
const parallelArgs = parallel === undefined ? [] : ["--parallel", String(parallel)];
if (!options["--app"]) throw Error("--app <Ghost code directory> is required");
const app = resolve(options["--app"]);
const binary = resolve(options["--binary"] ?? join(root, "bin", process.platform === "win32" ? "doppel.exe" : "doppel"));
const config = JSON.parse(readFileSync(join(app, "doppel.json"), "utf8"));
const scenarios = Object.keys(config.scenarios);
const store = mkdtempSync(join(tmpdir(), "doppel-bench-ghost-"));
// doppel starts `node` from PATH: this Node, the one Ghost supports.
const env = { ...process.env, PATH: dirname(process.execPath) + delimiter + process.env.PATH };

function cli(args, { ok = [0], bin = binary } = {}) {
  const start = performance.now();
  const r = spawnSync(bin, [...args, "--config", join(app, "doppel.json"), "--store", store, "--json"], { encoding: "utf8", env, timeout: 900_000, maxBuffer: 1 << 30 });
  if (!ok.includes(r.status)) throw Error(args.join(" ") + `: exit ${r.status}\n` + (r.stdout ?? "").slice(-4000) + r.stderr + (r.error ?? ""));
  return { ms: performance.now() - start, data: JSON.parse(r.stdout) };
}

function bytes(path) {
  let n = 0;
  for (const e of readdirSync(path, { withFileTypes: true })) {
    const p = join(path, e.name);
    if (e.isDirectory()) n += bytes(p);
    else if (e.isFile()) n += statSync(p).size;
  }
  return n;
}

// The snapshot build's phases, from its logs: setup ends when the last setup log was last written,
// the seed starts once the app is ready (its log is created then) and ends at its last write, and
// the rest (stopping the app, reading the state, publishing the build) is saving.
function phases(dir, start, end) {
  const logs = join(dir, "logs");
  const setupEnd = Math.max(...readdirSync(logs).filter((f) => f.startsWith("setup-")).map((f) => statSync(join(logs, f)).mtimeMs));
  const seed = statSync(join(logs, "seed-0.log"));
  return { setup: setupEnd - start, boot: seed.birthtimeMs - setupEnd, seed: seed.mtimeMs - seed.birthtimeMs, save: end - seed.mtimeMs };
}

// The requests the seed sent to Ghost, from its proxy recording.
function seedRequests(dir) {
  const lines = readFileSync(join(dir, "logs", "seed-calls.jsonl"), "utf8").split("\n").filter(Boolean).map((l) => JSON.parse(l));
  return { to_ghost: lines.filter((c) => c.service === "app").length };
}

// What a run's recording holds, by the report section each call lands in: emails from SMTP and
// Mailgun (one per recipient), webhooks the sink received, Slack messages, other calls per fake.
function recording(dir) {
  const counts = { requests: 0, emails: 0, webhooks: 0, messages: 0, blocked: 0, calls: {} };
  for (const line of readFileSync(join(dir, "calls.jsonl"), "utf8").split("\n").filter(Boolean)) {
    const c = JSON.parse(line);
    if (c.service === "app") counts.requests++;
    else if (c.service === "blocked") counts.blocked++;
    else if (c.service === "mail" && c.path === "DATA" && c.status === 250) counts.emails++;
    else if (c.service === "mailgun" && /\/messages$/.test(c.path) && c.status === 200) counts.emails += [].concat(c.request?.to ?? []).flatMap((t) => String(t).split(",")).length;
    else if (c.service === "webhooks") counts.webhooks++;
    else if (c.service === "slack" && c.status === 200 && c.kind === "request" && c.method === "POST") counts.messages++;
    else counts.calls[`${c.service} ${c.kind}`] = (counts.calls[`${c.service} ${c.kind}`] ?? 0) + 1;
  }
  return counts;
}

function freePort() {
  return new Promise((done) => {
    const s = createServer().listen(0, "127.0.0.1", () => {
      const { port } = s.address();
      s.close(() => done(port));
    });
  });
}

// Ghost's own startup outside doppel: spawn to "Ghost booted", on a copy of the snapshot's database
// and content, with the configuration doppel would give it but no fixed clock or seed. Only the
// Node shim's outbound guard is loaded (DOPPEL_OUTBOUND_PROXY at a closed port): every connection
// that leaves the machine is refused, and the fakes' addresses point at closed loopback ports.
async function startup(snapshot) {
  const dir = mkdtempSync(join(tmpdir(), "doppel-bench-ghost-boot-"));
  cpSync(join(snapshot, "state", "ghost.db"), join(dir, "ghost.db"));
  cpSync(join(snapshot, "files", "content"), join(dir, "content"), { recursive: true });
  const port = await freePort();
  const closed = "127.0.0.1";
  const url = config.env.GHOST_URL.replace("${DOPPEL_APP_PUBLIC_URL}", `http://${config.app.host}`);
  const ghostEnv = {
    ...env, NODE_ENV: "development", url, server__host: "127.0.0.1", server__port: String(port),
    database__client: "better-sqlite3", database__connection__filename: join(dir, "ghost.db"), paths__contentPath: join(dir, "content"),
    logging__transports: '["stdout"]', privacy__useGravatar: "false", stripeDirect: "true", WEBHOOK_SECRET: "whsec_bench",
    mail__transport: "SMTP", mail__options__host: closed, mail__options__port: "1", mail__options__secure: "false", mail__options__ignoreTLS: "true",
    STRIPE_API_HOST: closed, STRIPE_API_PORT: "1", STRIPE_API_PROTOCOL: "http",
    DOPPEL_OUTBOUND_PROXY: "http://127.0.0.1:1",
  };
  for (const k of ["NODE_OPTIONS", "DOPPEL_CLOCK", "DOPPEL_SEED", "DOPPEL_FAKE_STRIPE_URL"]) delete ghostEnv[k];
  return await new Promise((done, fail) => {
    const start = performance.now();
    const child = spawn(process.execPath, ["--require", join(root, "internal", "shim", "node.cjs"), "index.js"], { cwd: app, env: ghostEnv, stdio: ["ignore", "pipe", "pipe"] });
    let out = "", elapsed;
    const timeout = setTimeout(() => { child.kill(); fail(Error("Ghost startup timed out: " + out.slice(-2000))); }, 180_000);
    const watch = (data) => {
      out += data;
      if (elapsed === undefined && out.includes("Ghost booted in")) {
        elapsed = performance.now() - start;
        child.kill();
      }
    };
    child.stdout.on("data", watch);
    child.stderr.on("data", watch);
    child.on("exit", () => {
      clearTimeout(timeout);
      if (elapsed === undefined) fail(Error("Ghost exited before booting: " + out.slice(-2000)));
      else done(elapsed);
    });
  });
}

let first, sizes;
const samples = [];
// Same-code diffs that weren't empty: each is recorded, with the sections that differed.
const nonEmpty = [];
const sections = (d) => Object.fromEntries(Object.entries(d ?? {}).filter(([, v]) => Array.isArray(v) && v.length).map(([k, v]) => [k, v.length]));
for (let i = -1; i < iterations; i++) {
  const s = { run: {}, diff: {}, check: {} };
  const start = Date.now();
  let r = cli(["snapshot", "base", "--replace"]);
  s.snapshot = r.ms;
  s.snapshot_internal = r.data.duration_ms;
  s.snapshot_phases = phases(r.data.path, start, Date.now());
  s.seed_requests = seedRequests(r.data.path).to_ghost;
  const snap = r.data;
  s.startup = await startup(snap.path);
  const n = i + 1;
  r = cli(["fork", "base", `f${n}`]);
  s.fork = r.ms;
  const runs = {};
  for (const sc of scenarios) {
    cli(["fork", "base", `${sc}-a${n}`]);
    cli(["fork", "base", `${sc}-b${n}`]);
    r = cli(["run", `${sc}-a${n}`, "--scenario", sc]);
    s.run[sc] = r.ms;
    runs[sc] = r.data;
    cli(["run", `${sc}-b${n}`, "--scenario", sc]);
    r = cli(["diff", `${sc}-a${n}`, `${sc}-b${n}`], { ok: [0, 1] });
    s.diff[sc] = r.ms;
    if (!r.data.equal) nonEmpty.push({ iteration: n, command: "diff", scenario: sc, sections: sections(r.data) });
  }
  for (const sc of scenarios) {
    r = cli(["check", "--code", app, "--scenario", sc, "--control=off"], { ok: [0, 1] });
    s.check[sc] = r.ms;
    if (r.data.changed) nonEmpty.push({ iteration: n, command: "check", scenario: sc, sections: sections(r.data.scenarios[0].diff) });
  }
  r = cli(["check", "--code", app, "--scenario", "all", "--control=off", ...parallelArgs], { ok: [0, 1] });
  s.check.all = r.ms;
  for (const x of r.data.scenarios) if (x.changed) nonEmpty.push({ iteration: n, command: "check all", scenario: x.name, sections: sections(x.diff) });
  if (i === -1) {
    first = s;
    const forkDir = join(store, "forks", `f${n}`);
    sizes = {
      snapshot_bytes: bytes(snap.path), fork_bytes: bytes(forkDir), fork_method: JSON.parse(readFileSync(join(forkDir, "fork.json"), "utf8")).method ?? null,
      files_tracked: snap.files, rows: snap.rows, rows_total: Object.values(snap.rows).reduce((a, b) => a + b, 0),
      tables: Object.keys(snap.rows).length, tables_with_rows: Object.values(snap.rows).filter((v) => v > 0).length,
      per_scenario: Object.fromEntries(scenarios.map((sc) => [sc, { calls: runs[sc].calls, blocked_hosts: runs[sc].blocked_hosts ?? [], recording: recording(runs[sc].dir) }])),
    };
  } else samples.push(s);
  save(false);
  process.stderr.write(`iteration ${n}/${iterations}: snapshot ${s.snapshot.toFixed(0)} ms, startup ${s.startup.toFixed(0)} ms, check all ${s.check.all.toFixed(0)} ms\n`);
}

function median(values) {
  return [...values].sort((a, b) => a - b)[Math.floor(values.length / 2)];
}
function medians(list) {
  const out = {};
  for (const key of Object.keys(list[0])) {
    out[key] = typeof list[0][key] === "object" ? medians(list.map((x) => x[key])) : median(list.map((x) => x[key]));
  }
  return out;
}
function ranges(list) {
  const out = {};
  for (const key of Object.keys(list[0])) {
    out[key] = typeof list[0][key] === "object" ? ranges(list.map((x) => x[key])) : [Math.min(...list.map((x) => x[key])), Math.max(...list.map((x) => x[key]))];
  }
  return out;
}
var compare;
// Written after every iteration, so an interrupted benchmark keeps what it measured.
function save(done) {
  const result = {
    measured_at: new Date().toISOString(), complete: done, node: process.version, platform: process.platform, cpu: cpus()[0]?.model, logical_cpus: cpus().length,
    memory_bytes: totalmem(), iterations, iterations_done: samples.length, binary: relative(root, binary).replaceAll("\\", "/"),
    ghost: JSON.parse(readFileSync(join(app, "package.json"), "utf8")).version, scenarios, check_parallel: parallel ?? "default", control: "off",
    seed_sends_requests: "one at a time (each awaited before the next)", same_code_not_empty: nonEmpty,
    medians_ms: samples.length ? medians(samples) : null, ranges_ms: samples.length ? ranges(samples) : null, sizes, newsletter_diff_compare: compare ?? null,
    first_iteration: first, samples,
  };
  const json = JSON.stringify(result, null, 2) + "\n";
  if (options["--output"]) writeFileSync(resolve(options["--output"]), json);
  return json;
}

// The newsletter scenario's diff with another doppel binary (an older version), against the last
// iteration's two forks, alternating with this binary: three timings each.
if (options["--compare-binary"]) {
  const other = resolve(options["--compare-binary"]);
  const a = `newsletter-a${iterations}`, b = `newsletter-b${iterations}`;
  compare = { forks: [a, b], binary: [], compare_binary: [], compare_binary_path: other.replaceAll("\\", "/").split("/").pop() };
  for (let k = 0; k < 3; k++) {
    let r = cli(["diff", a, b], { bin: other, ok: [0, 1] });
    compare.compare_binary.push(r.ms);
    r = cli(["diff", a, b], { ok: [0, 1] });
    compare.binary.push(r.ms);
  }
}
process.stdout.write(save(true));
