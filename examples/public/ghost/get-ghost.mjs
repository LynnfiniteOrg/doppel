// Makes a Ghost code directory for doppel: the Ghost 6.77.0 release build, its production
// dependencies from Ghost's own lockfile, and this example's doppel files.
//
//   node get-ghost.mjs <directory>
//
// Run it with Node 22.23.5+ or 24.22.3+ (Ghost 6.77's range) on PATH. The first run downloads the
// release (15 MB) and installs its dependencies (pnpm 12.16.1 through npx); this is the only step
// that uses the network; pnpm keeps its package store beside the directory. Later runs only copy
// this example's files again.
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { copyFileSync, existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { gunzipSync } from "node:zlib";

const VERSION = "6.77.0";
const URL_ = `https://github.com/TryGhost/Ghost/releases/download/v${VERSION}/ghost-${VERSION}.tgz`;
const SHA256 = "3960dcf5e6eb6c21d14b94b7c65895c6030faeb5e2c686900dccd94ce24c06f6";
const PNPM = "pnpm@12.16.1";

const dir = resolve(process.argv[2] ?? "");
if (!process.argv[2]) throw new Error("usage: node get-ghost.mjs <directory>");
const [major, minor, patch] = process.versions.node.split(".").map(Number);
const ok = (major === 22 && (minor > 23 || (minor === 23 && patch >= 5))) || (major === 24 && (minor > 22 || (minor === 22 && patch >= 3)));
if (!ok) throw new Error(`Ghost ${VERSION} needs Node ^22.23.5 || ^24.22.3; this is ${process.version}`);

const stamp = join(dir, ".doppel-ghost-ready");
if (!existsSync(stamp)) {
  mkdirSync(dir, { recursive: true });
  const tgz = join(dirname(dir), `ghost-${VERSION}.tgz`);
  if (!existsSync(tgz) || sha256(readFileSync(tgz)) !== SHA256) {
    const res = await fetch(URL_);
    if (!res.ok) throw new Error(`download ${URL_}: ${res.status}`);
    const data = Buffer.from(await res.arrayBuffer());
    if (sha256(data) !== SHA256) throw new Error(`${URL_} has SHA-256 ${sha256(data)}, want ${SHA256}`);
    writeFileSync(tgz, data);
  }
  untar(gunzipSync(readFileSync(tgz)), dir);
  // npm's npx, run by this Node without a shell, so paths with spaces stay whole on Windows.
  const npxCli = [join(dirname(process.execPath), "node_modules", "npm", "bin", "npx-cli.js"),
    join(dirname(process.execPath), "..", "lib", "node_modules", "npm", "bin", "npx-cli.js")].find((p) => existsSync(p));
  if (!npxCli) throw new Error(`no npx beside ${process.execPath}`);
  const npx = spawnSync(process.execPath, [npxCli, "-y", PNPM, "install", "--prod", "--frozen-lockfile", "--store-dir", join(dirname(dir), "pnpm-store")], { cwd: dir, stdio: "inherit" });
  if (npx.status !== 0) throw new Error(`${PNPM} install failed (${npx.status ?? npx.error})`);
  writeFileSync(stamp, `${VERSION}\n`);
}
const example = dirname(fileURLToPath(import.meta.url));
for (const name of readdirSync(example)) {
  if (name.startsWith("doppel")) copyFileSync(join(example, name), join(dir, name));
}
console.log(JSON.stringify({ ghost: VERSION, dir }));

function sha256(data) {
  return createHash("sha256").update(data).digest("hex");
}

// A tar reader for the release archive: regular files and directories, with long names from pax
// ("x") or GNU ("L") headers. Paths may not leave the destination.
function untar(tar, dest) {
  let longName = null;
  for (let off = 0; off + 512 <= tar.length; ) {
    const header = tar.subarray(off, off + 512);
    if (header.every((b) => b === 0)) break;
    const field = (start, len) => header.subarray(start, start + len).toString("utf8").replace(/\0.*$/s, "");
    const size = parseInt(field(124, 12).trim() || "0", 8);
    const type = field(156, 1) || "0";
    const body = tar.subarray(off + 512, off + 512 + size);
    off += 512 + Math.ceil(size / 512) * 512;
    if (type === "x") {
      const m = /\d+ path=([^\n]*)\n/.exec(body.toString("utf8"));
      if (m) longName = m[1];
      continue;
    }
    if (type === "L") {
      longName = body.toString("utf8").replace(/\0.*$/s, "");
      continue;
    }
    if (type === "g") continue;
    const prefix = field(345, 155);
    let name = longName ?? (prefix ? `${prefix}/${field(0, 100)}` : field(0, 100));
    longName = null;
    name = name.replace(/^package\//, "");
    const target = resolve(dest, name);
    if (!target.startsWith(resolve(dest))) throw new Error(`archive path leaves the directory: ${name}`);
    if (type === "5") {
      mkdirSync(target, { recursive: true });
    } else if (type === "0" || type === "7") {
      mkdirSync(dirname(target), { recursive: true });
      writeFileSync(target, body);
    }
  }
}
