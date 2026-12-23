import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const [base, token] = process.argv.slice(2);
const source = readFileSync(new URL("../web/session.js", import.meta.url), "utf8");

// load opens the page in a tab; pass the same storage again to reload it.
function load(hash, storage = new Map()) {
  const log = [];
  const listeners = {};
  const location = { pathname: "/", hash };
  const page = {
    location,
    history: { replaceState: (_state, _title, url) => { location.hash = new URL(url, base).hash; } },
    sessionStorage: {
      getItem: (k) => storage.get(k) ?? null,
      setItem: (k, v) => storage.set(k, v),
      removeItem: (k) => storage.delete(k),
    },
    addEventListener: (name, fn) => { listeners[name] = fn; },
    fetch: (path, opts) => fetch(base + path, opts),
    AbortController, TextDecoderStream, setTimeout,
  };
  page.window = page;
  vm.runInNewContext(source, page);
  page.doppelSession.start({
    signedIn: () => log.push("in"),
    signedOut: () => log.push("out"),
    disconnected: () => log.push("disconnected"),
    event: (name, data) => log.push(`${name} ${data}`),
  });
  return { log, location, storage, session: page.doppelSession, setHash: (h) => { location.hash = h; listeners.hashchange(); } };
}

async function until(tab, want) {
  const deadline = Date.now() + 15000;
  while (tab.log.length < want.length && Date.now() < deadline) await new Promise((r) => setTimeout(r, 20));
  assert.deepEqual(tab.log, want);
}

const link = "#token=" + token;
const old = "#token=" + "0".repeat(token.length);

// The link signs the tab in, leaves the address bar, and the stream reconnects.
const tab = load(link);
assert.equal(tab.location.hash, "");
await until(tab, ["in", "connected {}", "disconnected", "connected {}"]);

// Reloading keeps the tab signed in.
await until(load("", tab.storage), ["in", "connected {}"]);

// A tab without a token, or with one from an earlier start, asks for the link.
const fresh = load("");
await until(fresh, ["out"]);
assert.equal(fresh.session.active(), false);
const stale = load(old);
await until(stale, ["in", "out"]);
assert.equal(stale.storage.size, 0);

// Opening the printed link in that same tab signs it in without a reload.
stale.setHash(link);
assert.equal(stale.location.hash, "");
await until(stale, ["in", "out", "in", "connected {}"]);

process.exit(0);
