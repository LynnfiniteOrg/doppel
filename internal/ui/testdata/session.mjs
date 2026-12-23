import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const [base, token] = process.argv.slice(2);
const source = readFileSync(new URL("../web/session.js", import.meta.url), "utf8");

// load opens the page in a tab; pass the same storage again to reload it.
function load(hash, storage = new Map(), overrides = {}) {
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
    AbortController, TextDecoderStream, setTimeout, ...overrides,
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

const settle = () => new Promise((r) => setTimeout(r, 50));

// loadScripted opens the page with answers and timers controlled by the test.
function loadScripted(hash) {
  const streams = [];
  const timers = [];
  const answers = [];
  const fetchScripted = (path, { signal }) => {
    if (path !== "/api/events") return new Promise((resolve) => answers.push((status) => resolve(new Response("{}", { status }))));
    const stream = { open: true };
    const body = new ReadableStream({
      start(c) {
        stream.send = (bytes) => c.enqueue(bytes);
        stream.end = () => { stream.open = false; c.close(); };
        signal.addEventListener("abort", () => { if (stream.open) { stream.open = false; c.error(signal.reason); } });
      },
    });
    streams.push(stream);
    return Promise.resolve(new Response(body));
  };
  const tab = load(hash, new Map(), { fetch: fetchScripted, setTimeout: (run, ms) => timers.push({ run, ms }) });
  return { ...tab, streams, timers, answers };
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

// Frames arrive whole when a chunk holds several of them or ends inside one.
const utf8 = new TextEncoder();
const framed = loadScripted(link);
await settle();
framed.streams[0].send(utf8.encode("event: a\ndata: 1\n\nevent: b\ndata: 2\n\n: ping\n\nevent: c\ndata: 3\n\n"));
for (const byte of utf8.encode("event: d\ndata: é\n\n")) framed.streams[0].send(Uint8Array.of(byte));
await settle();
assert.deepEqual(framed.log, ["in", "a 1", "b 2", "c 3", "d é"]);

// A lost stream is opened again only after a pause.
framed.streams[0].end();
await settle();
assert.equal(framed.log.at(-1), "disconnected");
assert.equal(framed.streams.length, 1);
assert.deepEqual(framed.timers.map((t) => t.ms), [3000]);
framed.timers[0].run();
await settle();
assert.equal(framed.streams.length, 2);

// A new link replaces the open stream instead of adding one.
const relinked = loadScripted(old);
await settle();
const late = relinked.session.request("/api/state");
relinked.setHash(link);
await settle();
assert.deepEqual(relinked.streams.map((s) => s.open), [false, true]);

// A late refusal of the earlier token keeps the new one signed in.
relinked.answers[0](401);
assert.equal((await late).status, 401);
assert.deepEqual(relinked.log, ["in", "in"]);
assert.equal(relinked.session.active(), true);
assert.deepEqual([...relinked.storage.values()], [token]);

process.exit(0);
