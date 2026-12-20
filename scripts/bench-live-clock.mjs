// node scripts/bench-live-clock.mjs --iterations 5 ./before ./after
// Time complete runs on fresh forks, excluding snapshot and fork creation.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { copyFileSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { parseArgs } from "node:util";

const clock = "2026-01-05T09:00:00Z", base = Date.parse(clock), step = 500;
const reads = 1_000_000, requests = 10;

function readClock(expected, count) {
  for (let i = 0; i < count; i++) {
    if (Date.now() !== expected) throw Error("clock drifted from " + expected);
  }
}

if (process.argv[2] === "serve") {
  readClock(base, reads);
  createServer((req, res) => res.end(String(Date.now()))).listen(Number(process.env.DOPPEL_PORT));
} else if (process.argv[2] === "visit") {
  for (let i = 0; i < requests; i++) {
    readClock(base + i * step, reads / requests);
    const response = await fetch(process.env.DOPPEL_APP_URL + "/next");
    assert.equal(await response.text(), String(base + (i + 1) * step));
  }
  assert.equal(Date.now(), base + requests * step);
} else {
  const { values, positionals } = parseArgs({
    options: { iterations: { type: "string", default: "5" } }, allowPositionals: true,
  });
  const iterations = Number(values.iterations);
  assert.ok(Number.isInteger(iterations) && iterations > 0, "--iterations must be positive");
  assert.ok(positionals.length, "provide at least one path to a doppel binary");
  const app = mkdtempSync(join(tmpdir(), "doppel-bench-clock-"));
  try {
    copyFileSync(new URL(import.meta.url), join(app, "clock.mjs"));
    writeFileSync(join(app, "doppel.json"), JSON.stringify({
      clock, clock_step: step + "ms", state: { type: "sqlite", databases: ["app.db"] },
      app: { command: [process.execPath, "clock.mjs", "serve"], ready: { path: "/ready" } },
      scenarios: { default: { command: [process.execPath, "clock.mjs", "visit"] } },
    }));
    const builds = positionals.map((binary, index) => {
      const store = join(app, "store-" + index);
      const exe = resolve(binary);
      const cli = (...args) => {
        const start = performance.now();
        const result = spawnSync(exe, [...args, "--store", store, "--json"], {
          cwd: app, encoding: "utf8", timeout: 120_000,
        });
        const wall = performance.now() - start;
        if (result.error) throw result.error;
        if (result.status !== 0) throw Error(result.stdout + result.stderr);
        return { wall, data: JSON.parse(result.stdout) };
      };
      cli("snapshot", "base");
      return { binary, cli, samples: [] };
    });
    for (let i = 0; i <= iterations; i++) {
      for (const { binary, cli, samples } of i % 2 ? builds.toReversed() : builds) {
        const fork = "run-" + i;
        cli("fork", "base", fork);
        const { wall, data } = cli("run", fork);
        assert.ok(data.ok);
        assert.equal(data.calls.app, requests);
        const { app_start_ms, scenario_ms } = data.cost.timings;
        console.log(binary, i || "warmup", { wall_ms: Number(wall.toFixed(3)), app_start_ms, scenario_ms });
        if (i) samples.push(wall);
      }
    }
    for (const { binary, samples } of builds) {
      samples.sort((a, b) => a - b);
      const mid = Math.floor(samples.length / 2);
      const median = samples.length % 2 ? samples[mid] : (samples[mid - 1] + samples[mid]) / 2;
      console.log(binary, "median", median.toFixed(1), "ms");
    }
  } finally {
    rmSync(app, { recursive: true, force: true });
  }
}
