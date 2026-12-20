// Install-time preparation of the official SDKs. Application files stay separate,
// and each TypeScript file is checked against its source before loading.
import * as modules from "node:module";
import { createHash } from "node:crypto";
import { mkdir, mkdtemp, readdir, readFile, rename, rmdir, unlink, writeFile } from "node:fs/promises";
import { spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import { join } from "node:path";

const root = new URL("./", import.meta.url);
const directory = new URL(".providers/", root);
const manifestURL = new URL("manifest.json", directory);
const inputNames = ["package-lock.json", "node_modules/.package-lock.json", "build-providers.mjs"];

async function hashInputs() {
  const inputs = {};
  for (const name of inputNames) {
    inputs[name] = createHash("sha256").update(await readFile(new URL(name, root))).digest("hex");
  }
  return inputs;
}

// A Windows job can be terminated before Node flushes the compile cache.
// Populate it at install time using the verified bundle's final filename.
function warmProviderCache(bundle) {
  if (process.platform !== "win32" || !modules.enableCompileCache) return;
  try {
    if (!modules.getCompileCacheDir?.()) modules.enableCompileCache(fileURLToPath(new URL("cache/", directory)));
    if (!modules.getCompileCacheDir?.()) return;
    modules.createRequire(import.meta.url)(fileURLToPath(bundle));
    modules.flushCompileCache?.();
  } catch {
    // A read-only cache or a concurrent install can leave this to the app.
  }
}

// Use Node's own type stripping, which keeps the original line numbers. This
// step is optional on older Node versions and when a file is being edited.
if (typeof modules.stripTypeScriptTypes === "function" && typeof modules.registerHooks === "function") {
  const files = {};
  const hash = text => createHash("sha256").update(text).digest("hex");
  const sources = (await readdir(new URL("src/", root))).filter(name => name.endsWith(".ts"));
  for (const name of ["scenario.ts", "scenario-double-booking.ts", ...sources.map(name => "src/" + name)]) {
    try {
      const source = await readFile(new URL(name, root), "utf8");
      const code = modules.stripTypeScriptTypes(source, { mode: "strip" });
      files[name] = { source: hash(source), code, output: hash(code) };
    } catch {
      // The normal loader will report any error when the file is requested.
    }
  }
  await mkdir(directory, { recursive: true });
  await writeAtomic(new URL("typescript.json", directory), JSON.stringify({ node: process.version, files }));
}

if (!process.argv.includes("--force")) {
  try {
    const inputs = await hashInputs();
    const fingerprint = createHash("sha256").update(JSON.stringify(inputs)).digest("hex");
    const current = `providers-${fingerprint}.cjs`;
    const bundle = new URL(current, directory);
    const existing = JSON.parse(await readFile(manifestURL, "utf8"));
    const matches = existing?.bundle === current &&
      typeof existing?.bundleSha256 === "string" &&
      existing?.inputs &&
      Object.keys(inputs).length === Object.keys(existing.inputs).length &&
      Object.entries(inputs).every(([k, v]) => existing.inputs[k] === v);
    if (matches) {
      const bundleSha = createHash("sha256").update(await readFile(bundle)).digest("hex");
      if (bundleSha === existing.bundleSha256) {
        warmProviderCache(bundle);
        process.exit(0);
      }
    }
  } catch {
    // Missing, unreadable or outdated: fall through to esbuild check and rebuild.
  }
}

// esbuild is a dev dependency. Without it (npm ci --omit=dev) there is no bundle, and the app
// imports the packages directly.
let build;
try {
  ({ build } = await import("esbuild"));
} catch (err) {
  // Only esbuild itself missing; a broken installation of it must still fail the install.
  if (err.code !== "ERR_MODULE_NOT_FOUND" || !err.message.includes("'esbuild'")) throw err;
  console.log("esbuild is not installed; the booking app will load its SDKs from node_modules");
  process.exit(0);
}
const inputs = await hashInputs();
const fingerprint = createHash("sha256").update(JSON.stringify(inputs)).digest("hex");
await mkdir(directory, { recursive: true });
const current = `providers-${fingerprint}.cjs`;
const bundle = new URL(current, directory);
const result = await build({
  stdin: { contents: `export {default as Stripe} from "stripe";
export {default as twilio} from "twilio";
export {Resend} from "resend";
export {S3Client, PutObjectCommand} from "@aws-sdk/client-s3";`, resolveDir: fileURLToPath(root) },
  outfile: fileURLToPath(bundle), bundle: true, platform: "node", format: "cjs",
  target: "node22", keepNames: true, write: false,
  mainFields: ["module", "main"], minifyWhitespace: true, minifySyntax: true,
  // Twilio lazy-loads dozens of generated service clients. Bundle the messaging
  // API used here. Other services remain available from their installed modules.
  plugins: [{
    name: "lazy-twilio-services",
    setup(builder) {
      builder.onResolve({ filter: /^\.\/[A-Z]/ }, ({ path, importer }) => {
        if (importer.replaceAll("\\", "/").endsWith("/twilio/lib/rest/Twilio.js") && path !== "./Api") {
          return { path: "twilio/lib/rest/" + path.slice(2), external: true };
        }
      });
    },
  }],
});
const contents = result.outputFiles[0].contents;
const bundleSha256 = createHash("sha256").update(contents).digest("hex");
// Publish the bundle only once the staged copy loads cleanly, so a broken build never clobbers an
// existing working bundle.
await writeAtomic(bundle, contents, "providers.cjs", staged => {
  const check = spawnSync(process.execPath, ["-e", "require(process.argv[1])", staged], { stdio: "inherit" });
  if (check.error) throw check.error;
  if (check.status !== 0) throw Error(`the provider bundle failed to load (exit ${check.status})`);
});
await writeAtomic(manifestURL, JSON.stringify({ inputs, bundle: current, bundleSha256 }) + "\n");
warmProviderCache(bundle);
// Earlier installations' bundles are unreachable once the manifest names this one. A running app
// has already read its bundle, so removing it is safe; one that can't be removed waits for the next.
for (const name of await readdir(directory)) {
  if (/^providers-[0-9a-f]{64}\.cjs$/.test(name) && name !== current) {
    await unlink(new URL(name, directory)).catch(() => {});
  }
}

// Publish complete files, including when an installation rebuild overlaps an active check.
async function writeAtomic(target, contents, filename = "output", verify = null) {
  const temporary = await mkdtemp(new URL(".building-", directory));
  const file = join(temporary, filename);
  try {
    await writeFile(file, contents);
    if (verify) verify(file);
    await rename(file, target);
  } finally {
    await unlink(file).catch(err => { if (err.code !== "ENOENT") throw err; });
    await rmdir(temporary);
  }
}
