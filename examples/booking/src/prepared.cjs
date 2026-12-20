// Only the Booking demo opts into these hooks. Let Node handle edits, other
// scripts, and installs made with a different TypeScript implementation.
const { createHash } = require("node:crypto");
const { readFileSync } = require("node:fs");
const modules = require("node:module");
const { join } = require("node:path");
const { pathToFileURL } = require("node:url");

const root = pathToFileURL(join(__dirname, "../")).href;
const hash = bytes => createHash("sha256").update(bytes).digest("hex");

function prepare() {
  if (typeof modules.registerHooks !== "function") return;
  let cache;
  try {
    cache = JSON.parse(readFileSync(new URL(".providers/typescript.json", root), "utf8"));
    if (cache.node !== process.version || !cache.files) return;
    if (!modules.getCompileCacheDir?.()) modules.enableCompileCache?.(join(__dirname, "../.providers/cache"));
  } catch {
    return;
  }
  modules.registerHooks({
    load(url, context, nextLoad) {
      if (url.startsWith(root) && url.endsWith(".ts")) {
        const entry = cache.files[url.slice(root.length)];
        if (typeof entry?.code === "string" && hash(entry.code) === entry.output &&
            hash(readFileSync(new URL(url))) === entry.source) {
          return { shortCircuit: true, format: "module", source: entry.code };
        }
      }
      return nextLoad(url, context);
    },
  });
}

prepare();
