// Show what splitting random streams changed in the booking demo. It runs
// scripts/fingerprint-booking.mjs with BINARY and each "streams" setting:
//
// - "process" draws as doppel did before streams per request and must reproduce the baseline saved
//   then (OLD_FINGERPRINT below);
// - "request" draws as doppel did before streams per file and must reproduce the baseline saved then
//   (REQUEST_FINGERPRINT);
// - "file", the default, must give the same fingerprint twice, and leave the same shape as
//   "request" in each scenario: whether it passed, and how many rows, calls and files it left. Its
//   values all differ, since the seed draws outside requests.
//
// Then, as when streams per request came, it pairs the ids each scenario creates under "process"
// and under "request" (users by email, bookings by user, slot and time) and the hashes of S3
// objects that hold them (sha256, md5 and CRC32, paired by object), replaces the old ones with the
// new, and requires every row, call, count, file and fake's state file to be identical.
//
//   node scripts/compare-booking-streams.mjs BINARY
//
// Run it from the repository root, with the demo's dependencies installed. Exits 1 if anything else
// differs.
import { spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { tmpdir } from "node:os";

// The booking fingerprint before streams per request (docs/benchmarks/windows-check-fingerprint.json
// at 92c1166).
const OLD_FINGERPRINT = "2a9b1b3123cf5d2533cdc8c6336072a0a927696af640950656635c2e57e7c02c";
// The booking fingerprint before streams per file (docs/benchmarks/windows-check-fingerprint.json at
// eb91161).
const REQUEST_FINGERPRINT = "b60a99487509a58b38d8ad4c1ba3ac1f9eb9eb12ed7a1eb5cc085ac2128f9445";

const [binary] = process.argv.slice(2);
if (!binary) throw Error("usage: compare-booking-streams.mjs BINARY");
const app = resolve("examples/booking");
const work = mkdtempSync(join(tmpdir(), "doppel-compare-"));
// The configs with other streams sit next to doppel.json, since commands run in the config's
// directory.
const processConfig = ".doppel.streams-process.json", requestConfig = ".doppel.streams-request.json";
const config = JSON.parse(readFileSync(join(app, "doppel.json"), "utf8"));
writeFileSync(join(app, processConfig), JSON.stringify({ ...config, streams: "process" }, null, 2));
writeFileSync(join(app, requestConfig), JSON.stringify({ ...config, streams: "request" }, null, 2));

function fingerprint(name, configFile) {
  const raw = join(work, name + ".raw.json");
  const result = spawnSync(process.execPath, ["scripts/fingerprint-booking.mjs", binary, join(work, name + ".json")],
    { encoding: "utf8", env: { ...process.env, FINGERPRINT_CONFIG: configFile, FINGERPRINT_RAW: raw } });
  if (result.status !== 0) throw Error(result.stdout + result.stderr);
  return { digest: result.stdout.trim().split("\n")[0], ...JSON.parse(readFileSync(raw, "utf8")) };
}

let failed = false;
try {
  const A = fingerprint("process", processConfig);
  const B = fingerprint("request", requestConfig);
  const F = fingerprint("file", "doppel.json"), again = fingerprint("file-again", "doppel.json");
  console.log(`streams "process": ${A.digest}${A.digest === OLD_FINGERPRINT ? " (the baseline before streams per request)" : ""}`);
  console.log(`streams "request": ${B.digest}${B.digest === REQUEST_FINGERPRINT ? " (the baseline before streams per file)" : ""}`);
  console.log(`streams "file": ${F.digest}, again: ${again.digest}`);
  if (A.digest !== OLD_FINGERPRINT) {
    console.log(`FAIL: streams "process" should draw as before streams per request, ${OLD_FINGERPRINT}`);
    failed = true;
  }
  if (B.digest !== REQUEST_FINGERPRINT) {
    console.log(`FAIL: streams "request" should draw as before streams per file, ${REQUEST_FINGERPRINT}`);
    failed = true;
  }
  if (F.digest !== again.digest) {
    console.log(`FAIL: streams "file" should draw the same values every time`);
    failed = true;
  }
  // The seed draws its users, rooms and history outside requests, so with "file" every seeded
  // value differs and nothing pairs one to one. What must not change is the shape: whether each
  // scenario passed, and how many rows, calls and files it left.
  const shape = (X) => Object.fromEntries(Object.entries(X.behavior).map(([sc, b]) => [sc, {
    ...Object.fromEntries(Object.entries(b).filter(([, v]) => v === null || typeof v !== "object")),
    tables: Object.fromEntries(Object.entries(b.tables).map(([t, rows]) => [t, rows.length])),
    calls: b.calls.length,
    files: Object.keys(X.contents).filter((k) => k.startsWith(`forks/${sc}/`)).length,
  }]));
  if (JSON.stringify(shape(F)) !== JSON.stringify(shape(B))) {
    console.log(`FAIL: streams "file" left another shape than "request":\n  ${JSON.stringify(shape(B))}\n  ${JSON.stringify(shape(F))}`);
    failed = true;
  } else {
    console.log(`streams "file": the same shape as "request": ${JSON.stringify(shape(F))}`);
  }
  for (const sc of Object.keys(A.behavior)) {
    const map = new Map(), kinds = {};
    const pair = (a, b, kind) => {
      if (a === undefined || b === undefined) throw Error(`${sc}: no ${kind} to pair`);
      if (map.has(a) && map.get(a) !== b) throw Error(`${sc}: ${a} pairs with ${map.get(a)} and ${b}`);
      if (!map.has(a)) kinds[kind] = (kinds[kind] ?? 0) + 1;
      map.set(a, b);
    };
    const rows = (X, t) => X.behavior[sc].tables[t].map(r => JSON.parse(r));
    const users = (X) => Object.fromEntries(rows(X, "users").map(u => [u.email, u.id]));
    const ua = users(A), ub = users(B);
    for (const email of Object.keys(ua)) if (ua[email] !== ub[email]) pair(ua[email], ub[email], "user id");
    const bookings = (X) => {
      const email = Object.fromEntries(rows(X, "users").map(u => [u.id, u.email]));
      return Object.fromEntries(rows(X, "bookings").map(b => [`${email[b.user_id]}|${b.slot_id}|${b.created_at}`, b.id]));
    };
    const ba = bookings(A), bb = bookings(B);
    for (const k of Object.keys(ba)) if (ba[k] !== bb[k]) pair(ba[k], bb[k], "booking id");
    const subst = (s) => { for (const [a, b] of map) s = s.split(a).join(b); return s; };
    // S3 objects named by a paired id, and the hashes of their contents.
    const s3 = (X) => JSON.parse(X.contents[`forks/${sc}/fakes/s3/index.json`] ?? "{\"buckets\":{}}");
    const ia = JSON.parse(subst(JSON.stringify(s3(A)))), ib = s3(B);
    for (const [bucket, { objects }] of Object.entries(ia.buckets)) {
      for (const [key, o] of Object.entries(objects)) {
        const n = ib.buckets[bucket]?.objects?.[key];
        if (!n || o.sha256 === n.sha256) continue;
        const content = (X, sha) => X.contents[`forks/${sc}/fakes/s3/blobs/${sha}`];
        if (subst(content(A, o.sha256)) !== content(B, n.sha256)) {
          console.log(`FAIL: ${sc}: s3 ${bucket}/${key} differs beyond its ids`);
          failed = true;
        }
        pair(o.sha256, n.sha256, "S3 sha256 of an object holding an id");
        pair(o.md5, n.md5, "S3 md5 (etag) of an object holding an id");
        if (o.checksum) pair(o.checksum.value, n.checksum.value, "S3 CRC32 of an object holding an id");
      }
    }
    const sorted = (v) => Array.isArray(v) ? [...v].sort() : v && typeof v === "object"
      ? Object.fromEntries(Object.entries(v).map(([k, r]) => [k, Array.isArray(r) ? [...r].sort() : r])) : v;
    const differs = [];
    for (const part of Object.keys(A.behavior[sc])) {
      if (["files", "fakes"].includes(part)) continue; // compared by content below
      if (JSON.stringify(sorted(JSON.parse(subst(JSON.stringify(A.behavior[sc][part]))))) !== JSON.stringify(sorted(B.behavior[sc][part]))) differs.push(part);
    }
    const prefix = `forks/${sc}/`;
    const fa = Object.fromEntries(Object.entries(A.contents).filter(([k]) => k.startsWith(prefix)).map(([k, v]) => [subst(k), subst(v)]));
    const fb = Object.fromEntries(Object.entries(B.contents).filter(([k]) => k.startsWith(prefix)));
    for (const k of new Set([...Object.keys(fa), ...Object.keys(fb)])) if (fa[k] !== fb[k]) differs.push(k.slice(prefix.length));
    console.log(`\n${sc}: paired ${JSON.stringify(kinds)}`);
    for (const [a, b] of map) console.log(`  ${a} -> ${b}`);
    if (differs.length > 0) {
      console.log(`  FAIL: differs beyond the paired values: ${differs.join(", ")}`);
      failed = true;
    } else {
      console.log(`  identical after pairing: ok, exit code, counts, ${Object.keys(B.behavior[sc].tables).length} tables, ` +
        `${B.behavior[sc].calls.length} calls, ${Object.keys(fb).length} files and fake state files`);
    }
  }
} finally {
  rmSync(join(app, processConfig), { force: true });
  rmSync(join(app, requestConfig), { force: true });
  rmSync(work, { recursive: true, force: true });
}
process.exit(failed ? 1 : 0);
