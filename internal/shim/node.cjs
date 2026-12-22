// doppel's Node runtime shim, loaded with --require through NODE_OPTIONS. It gives the process a
// fixed clock (DOPPEL_CLOCK) and randomness seeded by DOPPEL_SEED, so the same code does the same
// thing in every fork. Monotonic timers (performance.now, setTimeout) are left alone. It also
// blocks connections to hosts doppel doesn't fake (DOPPEL_OUTBOUND_PROXY).
//
// It is CommonJS on purpose: an --import preload makes Node run the main script through the ESM
// loader, which breaks require hooks such as ts-node's. --require changes nothing about loading.
"use strict";
const crypto = require("node:crypto");
const { syncBuiltinESMExports } = require("node:module");

// The compile cache. Node can keep the code it compiles for each module (CommonJS, ES module or
// TypeScript) in a directory and reuse it in a later process, which then skips parsing and
// compiling that module again. An entry is used only for the same absolute path, the same Node
// build and V8 flags, and a source of the same length and CRC32 checksum; anything else is
// compiled from source as before and replaces the entry. Base and branch, every fork and every
// scenario share doppel's cache, node-cache next to this file in the store. The cache only skips
// work: modules run the same code either way.
//
// It is left alone when the process already has a cache (NODE_COMPILE_CACHE, or a preload that
// enabled one before this file), and not enabled with NODE_DISABLE_COMPILE_CACHE=1 or
// DOPPEL_NODE_COMPILE_CACHE=0, or while V8 collects coverage, which functions from a cache would
// make less precise. Node writes new entries as a process exits, which an app doppel stops with a
// signal never does, so doppel asks the app's threads to write them first ("flush" in the idle
// signal below). A write that fails, as in a read-only store, leaves the module uncached.
//
// Preloads given on the command line (-r, --require) run after this file, and one of them may
// enable the app's own cache, as a loader that keeps compiled TypeScript might. So when there are
// any, doppel's cache waits: it is enabled once they have all loaded, or as soon as one of them
// loads a file that isn't built into Node, so that the code such a preload brings (a TypeScript
// compiler, instrumentation) is still cached. A preload that enables its own cache before loading
// any other file keeps it. The main module of a program is always loaded with a cache. Worker
// threads enable it at once.
const flushCompileCache = (() => {
  const modules = require("node:module");
  if (typeof modules.flushCompileCache !== "function" || process.env.DOPPEL_NODE_COMPILE_CACHE === "0") return undefined;
  const flush = () => { if (modules.getCompileCacheDir() !== undefined) modules.flushCompileCache(); };
  if (modules.getCompileCacheDir() !== undefined) return flush;
  if (process.env.NODE_V8_COVERAGE || process.execArgv.includes("--experimental-test-coverage")) return undefined;
  const enable = () => {
    if (modules.getCompileCacheDir() !== undefined) return;
    try { modules.enableCompileCache(require("node:path").join(__dirname, "node-cache")); } catch {}
  };
  let later = 0;
  if (require("node:worker_threads").isMainThread) {
    const args = process.execArgv;
    for (let i = 0; i < args.length; i++) {
      if (args[i] === "-r" || args[i] === "--require") { later++; i++; }
      else if (args[i].startsWith("--require=")) later++;
    }
  }
  if (later === 0) {
    enable();
    return flush;
  }
  const realLoad = modules._load;
  let depth = 0;
  const done = () => {
    later = 0;
    if (modules._load === waitingLoad) modules._load = realLoad;
    enable();
  };
  const waitingLoad = function (request, parent, isMain) {
    const preload = parent?.id === "internal/preload";
    if (later > 0 && !preload && (isMain || (depth > 0 && typeof request === "string" && !modules.isBuiltin(request)))) done();
    if (later === 0 || !preload) return Reflect.apply(realLoad, this, arguments);
    depth++;
    try {
      return Reflect.apply(realLoad, this, arguments);
    } finally {
      depth--;
      if (depth === 0 && later > 0 && --later === 0) done();
    }
  };
  modules._load = waitingLoad;
  return flush;
})();

const clock = Date.parse(process.env.DOPPEL_CLOCK ?? "");

// Which seeded stream this thread draws from: its key. This is the one place that chooses it.
//
// - A command doppel starts gets "<seed>/<role>" in DOPPEL_SEED, and its own process keeps exactly
//   that key, so a program that starts nothing draws what it always drew.
// - Every program a process starts gets "<key>/<program>.<n>" in its DOPPEL_SEED (see "Children"
//   below): the n-th child of that program the process started.
// - A worker thread gets "<process key>/w<threadId>". Preloads run in workers too, and Node numbers
//   threads 1, 2, ... in the order they are created, nested ones included.
// - A worker thread started while handling a request gets the key its starter chose for it (see
//   "Requests" below): "<request key>/w<n>".
const processKey = process.env.DOPPEL_SEED;
let seed = processKey;
// How streams are split: DOPPEL_STREAMS, "file" (the default), "request" or "process". A program or
// thread started with an environment of its own keeps its starter's setting: programs get it with
// their key (see "Children"), threads through environment data.
let streamsSetting = process.env.DOPPEL_STREAMS;
if (processKey !== undefined) {
  const threads = require("node:worker_threads");
  if (!threads.isMainThread) {
    seed = threads.getEnvironmentData("DOPPEL_INTERNAL_THREAD_KEY") ?? `${processKey}/w${threads.threadId}`;
    streamsSetting ??= threads.getEnvironmentData("DOPPEL_INTERNAL_STREAMS");
  }
  if (streamsSetting !== undefined) threads.setEnvironmentData("DOPPEL_INTERNAL_STREAMS", streamsSetting);
}

// A clock that steps (clock_step). doppel gives the build or run a clock that is fixed between
// requests and moves by DOPPEL_CLOCK_STEP_MS each time it passes a seed or scenario request to the
// app: request n is at DOPPEL_CLOCK_BASE + n x step. One clock serves the whole process: its worker
// threads share it through a SharedArrayBuffer, and it never goes backwards.
//
// - A process that receives a request doppel numbered (Doppel-Request: n, or "<n>.w<k>" for a
//   fake's delivery and "<n>.p<k>" for a realtime poll, which keep request n's time) moves its clock to request n's time as the
//   request arrives, before the app's handler runs. From then on requests alone move it: work
//   after the response, timers and jobs see the time of the latest request. The request code below
//   reads the header, once, for every server (http, https, http2), and calls clockRequest.
// - Until then (and in every other process: seed and scenario commands, the app's children) the
//   clock follows DOPPEL_CLOCK_FILE, which doppel rewrites before it passes each request on, read
//   at each reading of the clock. A command starts at DOPPEL_CLOCK, the clock as it started.
let clockNow = () => clock;
// clockRequest moves the clock to a numbered request's time; set only when the clock steps.
let clockRequest;
const clockStep = Number(process.env.DOPPEL_CLOCK_STEP_MS);
const clockBase = Date.parse(process.env.DOPPEL_CLOCK_BASE ?? "");
const mappedClock = process.env.DOPPEL_INTERNAL_MAPPED_CLOCK;
if (mappedClock !== undefined) delete process.env.DOPPEL_INTERNAL_MAPPED_CLOCK;
if (!Number.isNaN(clock) && process.env.DOPPEL_CLOCK_FILE && clockStep > 0 && !Number.isNaN(clockBase)) {
  const threads = require("node:worker_threads");
  const fs = require("node:fs");
  const readSync = fs.readSync;
  // [the clock in ms, 1 once a numbered request has arrived], shared with every thread.
  let shared, mapping = mappedClock;
  if (!threads.isMainThread) {
    try { shared = threads.getEnvironmentData("doppel.clock"); } catch {}
    try { mapping = threads.getEnvironmentData("doppel.mappedClock"); } catch {}
  }
  if (!(shared instanceof SharedArrayBuffer)) {
    shared = new SharedArrayBuffer(16);
    new BigInt64Array(shared)[0] = BigInt(clock);
  }
  try {
    threads.setEnvironmentData("doppel.clock", shared);
    if (mapping !== undefined) threads.setEnvironmentData("doppel.mappedClock", mapping);
  } catch {}
  const cell = new BigInt64Array(shared, 0, 1);
  const requested = new Int32Array(shared, 8, 1);
  const raise = (ms) => {
    const v = BigInt(ms);
    for (;;) {
      const cur = Atomics.load(cell, 0);
      if (cur >= v || Atomics.compareExchange(cell, 0, cur, v) === cur) return;
    }
  };
  // The file holds Unix nanoseconds, a little-endian int64. A value is kept only when two reads
  // agree, so a read that overlaps doppel's write is never used.
  let fd;
  try { fd = fs.openSync(process.env.DOPPEL_CLOCK_FILE, "r"); } catch {}
  const buf = Buffer.alloc(16);
  const readFile = () => {
    if (fd === undefined) return;
    try {
      for (let i = 0; i < 8; i++) {
        if (readSync(fd, buf, 0, 8, 0) !== 8 || readSync(fd, buf, 8, 8, 0) !== 8) return;
        const ns = buf.readBigInt64LE(0);
        if (ns === buf.readBigInt64LE(8)) return Number(ns / 1000000n);
      }
    } catch {
      fd = undefined; // closed under us: the clock stays where it is
    }
  };
  let follow = readFile, last = Number(Atomics.load(cell, 0));
  clockNow = () => {
    if (Atomics.load(requested, 0) === 0) {
      const ms = follow();
      if (ms > last && Atomics.load(requested, 0) === 0) {
        raise(ms);
        last = ms;
      }
    }
    return Number(Atomics.load(cell, 0));
  };
  const first = clockNow();
  // Setup runs before the proxy starts. The first read already has the
  // correct base, including a previous run's final clock on a reused fork.
  if (process.env.DOPPEL_INTERNAL_SETUP_CLOCK_FILE === process.env.DOPPEL_CLOCK_FILE) {
    if (fd !== undefined) fs.closeSync(fd);
    clockNow = () => Number(Atomics.load(cell, 0));
  } else if (mapping !== undefined && fd !== undefined) {
    // The native shim reads the mapped clock with one atomic load. Use it
    // only for the same open file, if Node's own clock agrees and an earlier
    // preload hasn't replaced it. Keep the file reader as the fallback.
    try {
      const { dev, ino } = fs.fstatSync(fd, { bigint: true });
      const now = Date.now;
      if (mapping === `${process.pid}:${dev}:${ino}` &&
          Function.prototype.toString.call(now) === "function now() { [native code] }" && now() === first) {
        follow = now;
        fs.closeSync(fd);
      }
    } catch {}
  }
  clockRequest = (number) => {
    const n = parseInt(number, 10); // "<n>.w<k>", a fake's delivery, keeps request n's time
    if (!(n >= 0)) return;
    Atomics.store(requested, 0, 1);
    raise(clockBase + n * clockStep);
  };
}

if (!Number.isNaN(clock)) {
  const RealDate = Date;
  function FakeDate(...args) {
    if (!new.target) return new RealDate(clockNow()).toString();
    return Reflect.construct(RealDate, args.length === 0 ? [clockNow()] : args, new.target);
  }
  FakeDate.prototype = RealDate.prototype;
  FakeDate.now = () => clockNow();
  FakeDate.parse = RealDate.parse;
  FakeDate.UTC = RealDate.UTC;
  Object.defineProperty(RealDate.prototype, "constructor", { value: FakeDate, writable: true, configurable: true });
  globalThis.Date = FakeDate;
}

// stream returns the seeded stream of 32-bit values for a key.
function stream(seed) {
  // cyrb128 hashes the seed text into four 32-bit words; sfc32 turns them into a stream.
  let h1 = 1779033703, h2 = 3144134277, h3 = 1013904242, h4 = 2773480762;
  for (let i = 0; i < seed.length; i++) {
    const k = seed.charCodeAt(i);
    h1 = h2 ^ Math.imul(h1 ^ k, 597399067);
    h2 = h3 ^ Math.imul(h2 ^ k, 2869860233);
    h3 = h4 ^ Math.imul(h3 ^ k, 951274213);
    h4 = h1 ^ Math.imul(h4 ^ k, 2716044179);
  }
  h1 = Math.imul(h3 ^ (h1 >>> 18), 597399067);
  h2 = Math.imul(h4 ^ (h2 >>> 22), 2869860233);
  h3 = Math.imul(h1 ^ (h3 >>> 17), 951274213);
  h4 = Math.imul(h2 ^ (h4 >>> 19), 2716044179);
  let a = (h1 ^ h2 ^ h3 ^ h4) >>> 0, b = (h2 ^ h1) >>> 0, c = (h3 ^ h1) >>> 0, d = (h4 ^ h1) >>> 0;
  const next = () => {
    a |= 0; b |= 0; c |= 0; d |= 0;
    const t = (((a + b) | 0) + d) | 0;
    d = (d + 1) | 0;
    a = b ^ (b >>> 9);
    b = (c + (c << 3)) | 0;
    c = (c << 21) | (c >>> 11);
    c = (c + t) | 0;
    return t >>> 0;
  };
  return next;
}

// Requests. Each request doppel sends the app carries its number in a Doppel-Request header: 1, 2,
// ... for seed and scenario requests, "<n>.w<k>" for the fakes' requests (webhooks) and "<n>.p<k>"
// for polls whose number depends on timing. The shim takes the header off before the app sees it, wherever an HTTP server receives a request (http, https,
// http2 and every framework built on them), and runs the request in a random stream of its own,
// "<key>/request/<n>": its handlers, everything they start (promises, timers, events), and the
// events of its request and response objects, through AsyncLocalStorage. So one more draw in one
// request no longer moves the values of every later one, and work a request leaves running after
// its response draws from that request's stream, not the next one's. Code that runs for no request
// (startup, timers and jobs set up at boot, requests without the header) draws from the thread's
// own stream, as before. Programs and threads a request starts are its own too: "<request
// key>/<program>.<n>" and "<request key>/w<n>", counted within the request.
//
// DOPPEL_STREAMS=process (config "streams": "process") turns this off: one stream per thread. The
// header is still taken off.
const requestStreams = seed !== undefined && streamsSetting !== "process"
  ? new (require("node:async_hooks").AsyncLocalStorage)() : undefined;
// currentRequest is the request the running code handles, { key, next, counts }, or undefined.
const currentRequest = () => requestStreams?.getStore();
{
  const net = require("node:net");
  const header = "doppel-request";
  const isHeader = (name, i) => i % 2 === 0 && typeof name === "string" && name.toLowerCase() === header;
  const strip = (raw) => {
    if (!Array.isArray(raw)) return;
    for (let i = raw.length - 2; i >= 0; i -= 2) if (isHeader(raw[i], i)) raw.splice(i, 2);
  };
  // fromMessage takes the header off an incoming request (http's IncomingMessage) and returns it.
  // headers and headersDistinct are built from rawHeaders when first read, so they are built first.
  const fromMessage = (req) => {
    const raw = req?.rawHeaders;
    const i = Array.isArray(raw) ? raw.findIndex(isHeader) : -1;
    if (i < 0) return undefined;
    const value = raw[i + 1];
    for (const name of ["headers", "headersDistinct"]) {
      const h = req[name];
      if (h !== null && typeof h === "object") delete h[header];
    }
    strip(raw);
    return value;
  };
  // fromStream takes it off an http2 stream's headers and raw headers.
  const fromStream = (headers, raw) => {
    if (headers === null || typeof headers !== "object" || headers[header] === undefined) return undefined;
    const value = headers[header];
    delete headers[header];
    strip(raw);
    return Array.isArray(value) ? value[0] : value;
  };
  // bind makes an emitter's events run in the request's stream.
  const bind = (emitter, store) => {
    if (emitter === null || typeof emitter !== "object" || typeof emitter.emit !== "function") return;
    const emit = emitter.emit;
    emitter.emit = function (...args) { return requestStreams.run(store, Reflect.apply, emit, this, args); };
  };
  const events = new Set(["request", "checkContinue", "checkExpectation", "upgrade", "connect"]);
  const parent = Object.getPrototypeOf(net.Server.prototype);
  // Every HTTP server is a net.Server (https and http2 through tls.Server), and none has an emit of
  // its own.
  net.Server.prototype.emit = function (type, ...args) {
    let number;
    if (type === "stream") number = fromStream(args[1], args[3]); // http2: stream, headers, flags, raw
    else if (events.has(type)) number = fromMessage(args[0]);
    // This is the one place the header is read. The clock moves to the request's time first, so
    // everything the request runs, from its first line in its own stream, sees that time.
    if (number !== undefined && /^\d+(\.[wp]\d+)?$/.test(number)) clockRequest?.(number);
    if (number === undefined || requestStreams === undefined || !/^\d+(\.[wp]\d+)?$/.test(number)) {
      return Reflect.apply(parent.emit, this, [type, ...args]);
    }
    const key = `${seed}/request/${number}`;
    const store = { key, next: stream(key), sites: new Map(), counts: new Map() };
    bind(args[0], store); // the request, or the http2 stream
    bind(args[1], store); // the response, or the socket of an upgrade
    return requestStreams.run(store, Reflect.apply, parent.emit, this, [type, ...args]);
  };
  if (requestStreams !== undefined) {
    // A worker thread a request starts gets "<request key>/w<n>", which its preload reads (see the
    // top). Node copies environment data into a worker as it constructs it.
    const threads = require("node:worker_threads");
    const name = "DOPPEL_INTERNAL_THREAD_KEY";
    threads.Worker = new Proxy(threads.Worker, {
      construct(target, args, newTarget) {
        const request = currentRequest();
        let key;
        if (request !== undefined) {
          const n = (request.counts.get("\0w") ?? 0) + 1;
          request.counts.set("\0w", n);
          key = `${request.key}/w${n}`;
        }
        const previous = threads.getEnvironmentData(name);
        threads.setEnvironmentData(name, key);
        try {
          return Reflect.construct(target, args, newTarget);
        } finally {
          threads.setEnvironmentData(name, previous);
        }
      },
    });
  }
}

// Call sites. Within a request's stream (and the thread's own, outside requests), each source file
// that draws has a stream of its own: "<key>#<site>", where the site names the file that called
// the random function: a package's file, installed or linked, by "node_modules/<package>/<path>"
// ("node_modules/knex/lib/util/nanoid.js"), and any other by its path relative to the directory the
// process started in ("core/server/services/x.js", "../shared/ids.js"); see siteOf below. A
// request that runs several pieces of work at once (rendering an email while another query runs)
// takes values in an order that depends on timing when they share one stream; split by file, a
// file's values depend only on the draws that file makes, in its own order, so a library that draws
// for every query can no longer move the values another file draws. What it doesn't cover: if
// timing decides which file makes a draw, one stream per request can happen to hide it and this
// doesn't. One more draw in a file changes that file's later values and nothing else's. A draw with
// no file to name (no JavaScript caller found) comes from the request's stream itself.
const withCallerSite = (() => {
  const path = require("node:path"), fs = require("node:fs");
  const start = process.cwd();
  const names = new Map(); // file name -> site
  const slashes = (p) => p.split(path.sep).join("/");
  // within: path relative to dir when it is dir or inside it, else undefined.
  const within = (dir, p) => {
    const relative = path.relative(dir, p);
    return relative === ".." || relative.startsWith(".." + path.sep) || path.isAbsolute(relative) ? undefined : relative;
  };
  // inPackage names a file outside the start directory by the nearest package.json with a name
  // above it, "<name>/<path in it>", looking no higher than the first directory that holds the
  // start directory: a package.json there or above (a monorepo's root, a home directory's) names
  // where the checkout is, not the file's package.
  const inPackage = (file) => {
    for (let dir = path.dirname(file); within(dir, start) === undefined; dir = path.dirname(dir)) {
      try {
        // Node reads a package.json that starts with a byte order mark, so this does too.
        const { name } = JSON.parse(fs.readFileSync(path.join(dir, "package.json"), "utf8").replace(/^﻿/, ""));
        if (typeof name === "string" && name !== "") return `${name}/${slashes(path.relative(dir, file))}`;
      } catch {
        // No package.json here, or one without a name: look further up.
      }
      if (path.dirname(dir) === dir) return undefined;
    }
    return undefined;
  };
  // siteOf names a file. Packages, installed or linked, are "node_modules/<package>/<path>", so no
  // file of the app's own ("knex/x.js" in its code) can share a stream with one.
  const siteOf = (file) => {
    if (file.startsWith("file:")) {
      try {
        file = require("node:url").fileURLToPath(file);
      } catch {
        return file;
      }
    }
    // V8's names for code given as text ("[eval]", "[worker eval]", a vm script's filename) are
    // names, not paths.
    if (!path.isAbsolute(file)) return file;
    const parts = file.split(/[\\/]/);
    const i = parts.lastIndexOf("node_modules");
    if (i >= 0 && i < parts.length - 1) return `node_modules/${parts.slice(i + 1).join("/")}`;
    const inside = within(start, file);
    if (inside !== undefined) return slashes(inside);
    // Outside the start directory, a path relative to it depends on where the checkout is, and two
    // checkouts can reach one linked package at different depths; a package's name doesn't. Code
    // with no package of its own (a sibling folder copied with the app) keeps its relative path.
    const linked = inPackage(file);
    if (linked !== undefined) return `node_modules/${linked}`;
    const relative = path.relative(start, file);
    return path.isAbsolute(relative) ? file : slashes(relative);
  };
  const frames = (_, callSites) => callSites;
  const find = (callSites) => {
    if (!Array.isArray(callSites)) return "";
    for (const callSite of callSites) {
      const file = callSite.getFileName?.();
      if (!file || file === __filename || file.startsWith("node:")) continue;
      let site = names.get(file);
      if (site === undefined) names.set(file, (site = siteOf(file)));
      return site;
    }
    return undefined;
  };
  // Math.random and randomUUID draw directly. Skipping their three shim
  // frames lets V8 capture just the nearest caller in the common case.
  // When code has no file, look back as far as before (24 minus those three).
  const capture = Object.getOwnPropertyDescriptor(Error, "captureStackTrace")?.value;
  const native = typeof capture === "function" &&
    Function.prototype.toString.call(capture) === "function captureStackTrace() { [native code] }";
  return (draw) => {
    const depths = draw ? [1, 21] : [5, 24];
    const callerSite = () => {
      // A custom capture hook should see the usual five frames and callerSite.
      if (draw && (!native || Object.getOwnPropertyDescriptor(Error, "captureStackTrace")?.value !== capture)) {
        return draw();
      }
      let site;
      for (const depth of depths) {
        const limit = Error.stackTraceLimit, prepare = Error.prepareStackTrace;
        let stack;
        try {
          Error.stackTraceLimit = depth;
          Error.prepareStackTrace = frames;
          const holder = {};
          Error.captureStackTrace(holder, callerSite);
          stack = holder.stack;
        } catch {
          // With Error frozen use the unsplit stream.
        } finally {
          try { Error.prepareStackTrace = prepare; } catch {}
          try { Error.stackTraceLimit = limit; } catch {}
        }
        site = find(stack);
        if (site !== undefined) break;
      }
      site ??= "";
      return draw ? draw(site) : site;
    };
    return callerSite;
  };
})();

if (seed !== undefined) {
  // next draws from the stream of the request the running code handles, or else the thread's own,
  // split by call site (above). With "streams": "request" the streams aren't split by call site,
  // and with "process" there is one stream per thread.
  const processNext = stream(seed);
  const processSites = new Map();
  const bySite = requestStreams !== undefined && streamsSetting !== "request";
  const callerSite = withCallerSite();
  const direct = (draw) => {
    const fn = bySite ? withCallerSite(draw) : () => draw("");
    return Object.defineProperty(fn, "name", { value: draw.name });
  };
  const current = requestStreams === undefined ? () => processNext : (site) => {
    const store = requestStreams.getStore();
    site ??= bySite ? callerSite() : "";
    if (site === "") return store?.next ?? processNext;
    const sites = store?.sites ?? processSites;
    let next = sites.get(site);
    if (next === undefined) sites.set(site, (next = stream(`${store?.key ?? seed}#${site}`)));
    return next;
  };
  const next = () => current()();

  const fillBytes = (bytes, next) => {
    for (let i = 0; i < bytes.length; i++) bytes[i] = next() & 0xff;
    return bytes;
  };
  const fill = (view) => {
    const next = current();
    fillBytes(new Uint8Array(view.buffer, view.byteOffset, view.byteLength), next);
    return view;
  };
  const randomBytes = (size, callback) => {
    const buf = fill(Buffer.alloc(size));
    if (typeof callback === "function") {
      process.nextTick(callback, null, buf);
      return;
    }
    return buf;
  };
  const randomFillSync = (buf, offset = 0, size) => {
    const view = ArrayBuffer.isView(buf) ? buf : new Uint8Array(buf);
    const end = size === undefined ? view.byteLength : offset + size;
    fill(new Uint8Array(view.buffer, view.byteOffset + offset, end - offset));
    return buf;
  };
  const randomUUID = direct(function randomUUID(site) {
    const b = fillBytes(Buffer.alloc(16), current(site));
    b[6] = (b[6] & 0x0f) | 0x40;
    b[8] = (b[8] & 0x3f) | 0x80;
    const h = b.toString("hex");
    return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`;
  });
  const randomInt = (min, max, callback) => {
    if (max === undefined || typeof max === "function") {
      callback = max;
      max = min;
      min = 0;
    }
    const n = min + Math.floor((next() / 4294967296) * (max - min));
    if (typeof callback === "function") {
      process.nextTick(callback, null, n);
      return;
    }
    return n;
  };

  Math.random = direct((site) => current(site)() / 4294967296);
  crypto.randomBytes = randomBytes;
  crypto.pseudoRandomBytes = randomBytes;
  crypto.randomFillSync = randomFillSync;
  crypto.randomFill = (buf, offset, size, callback) => {
    if (typeof offset === "function") [callback, offset, size] = [offset, 0, undefined];
    else if (typeof size === "function") [callback, size] = [size, undefined];
    randomFillSync(buf, offset, size);
    process.nextTick(callback, null, buf);
  };
  crypto.randomUUID = randomUUID;
  crypto.randomInt = randomInt;
  for (const target of [crypto.webcrypto, globalThis.crypto]) {
    if (!target) continue;
    for (const [name, value] of [["getRandomValues", fill], ["randomUUID", randomUUID]]) {
      try {
        Object.defineProperty(target, name, { value, writable: true, configurable: true });
      } catch {
        // Locked on this Node version; code using it keeps real randomness.
      }
    }
  }
}

// The process id. process.pid reads as a number derived from the process's key, the same in every
// fork and run of the same code, so ids that contain it (BSON ObjectIds, Message-IDs) repeat. Calls
// that hand a pid to the operating system translate it back to the real one: process.kill (through
// process._kill), os.getPriority, os.setPriority and process._debugProcess. A child this process
// starts learns its fixed pid, and presents it as process.ppid. A child's pid as its parent sees it
// (child.pid) stays real: the parent signals and waits on it. The real pid is
// process[Symbol.for("doppel.pid")]; native code, the diagnostic report and doppel's app_pid keep it.
let pids;
if (processKey !== undefined) {
  const threads = require("node:worker_threads");
  const os = require("node:os");
  const parentVar = "DOPPEL_INTERNAL_PARENT_PID";
  const real = process.pid, realParent = process.ppid;
  // FNV-1a of the key, into a number no real process can have, so a pid that leaves the process (a
  // pidfile a script kills, a lock another process checks) names no process rather than someone
  // else's: above 4194304, the ceiling of Linux's pid_max (macOS pids stay below 100000), and never
  // a multiple of 4, as every Windows process id is. 4194305-1077936127, below 2^31, which Node
  // requires of a pid handed back to it. Distinct programs collide with odds of 1 in 805306368.
  let h = 0x811c9dc5;
  for (let i = 0; i < processKey.length; i++) h = Math.imul(h ^ processKey.charCodeAt(i), 16777619);
  const n = (h >>> 0) % (3 * 2 ** 28);
  const fixed = 4194304 + 4 * Math.floor(n / 3) + (n % 3) + 1;
  // The parent's fixed and real pids, when the parent is a Node process under this shim: if this
  // process's real parent is another (a shell in between), process.ppid stays real. The variable
  // holds a real pid, so it is removed before the app can see it; workers get the result instead.
  let fixedParent;
  if (threads.isMainThread) {
    const [f, r] = String(process.env[parentVar] ?? "").split(":").map(Number);
    if (f > 0 && r === realParent) fixedParent = f;
    delete process.env[parentVar];
    try { threads.setEnvironmentData(parentVar, fixedParent); } catch {}
  } else {
    try { fixedParent = threads.getEnvironmentData(parentVar); } catch {}
  }
  Object.defineProperty(process, "pid", { value: fixed, writable: false, enumerable: true, configurable: true });
  if (fixedParent !== undefined) {
    delete process.ppid;
    Object.defineProperty(process, "ppid", { value: fixedParent, writable: true, enumerable: true, configurable: true });
  }
  Object.defineProperty(process, Symbol.for("doppel.pid"), { value: real });
  // Real pids of children this thread started and that are still running: never translated, even
  // if one equals a fixed pid.
  const children = new Set();
  const toReal = (pid) => {
    if (typeof pid !== "number" && typeof pid !== "string") return pid;
    const n = Number(pid), abs = Math.abs(n);
    if (!Number.isInteger(n) || children.has(abs)) return pid;
    if (abs === fixed) return Math.sign(n) * real; // -pid is the process group led by pid
    if (fixedParent !== undefined && abs === fixedParent) return Math.sign(n) * realParent;
    return pid;
  };
  const kill = process._kill;
  if (typeof kill === "function") process._kill = function (pid, ...rest) { return Reflect.apply(kill, this, [toReal(pid), ...rest]); };
  const debug = process._debugProcess;
  if (typeof debug === "function") process._debugProcess = function (pid, ...rest) { return Reflect.apply(debug, this, [toReal(pid), ...rest]); };
  const getPriority = os.getPriority, setPriority = os.setPriority;
  os.getPriority = function getPriority_(...args) {
    if (args.length > 0) args[0] = toReal(args[0]);
    return Reflect.apply(getPriority, this, args);
  };
  os.setPriority = function setPriority_(...args) {
    if (args.length > 1 && args[1] !== undefined) args[0] = toReal(args[0]); // otherwise args[0] is the priority
    return Reflect.apply(setPriority, this, args);
  };
  Object.defineProperty(os.getPriority, "name", { value: "getPriority" });
  Object.defineProperty(os.setPriority, "name", { value: "setPriority" });
  pids = {
    // childEnv tells a child its parent's pids.
    childEnv: (env) => { env[parentVar] = `${fixed}:${real}`; },
    // started notes a child's real pid while it runs.
    started: (child) => {
      const pid = child?.pid;
      if (typeof pid !== "number" || typeof child.once !== "function") return;
      children.add(pid);
      child.once("exit", () => children.delete(pid));
    },
  };
}

if (seed !== undefined) {
  // Children. Each program this thread starts gets its own key in DOPPEL_SEED: "<key>/<program>.<n>",
  // where <program> is the base name of the file started, lower-cased, without .exe, .cmd or .bat
  // (a shell, for exec and shell: true: "sh", or "cmd" on Windows), and n counts this thread's
  // children of that program from 1, in the order it starts them. Node's own functions call each
  // other (exec calls execFile), so only the outermost call counts. A DOPPEL_SEED the caller chose
  // itself, other than this thread's or the one it inherited, is left as it is.
  //
  // Every exported function is wrapped, because execSync and execFileSync start their child through
  // Node's internals rather than spawnSync. cluster.fork goes through fork. A process that replaces
  // itself (process.execve) keeps its key.
  const cp = require("node:child_process");
  const { promisify } = require("node:util");
  const counts = new Map();
  const program = (file) => String(file).split(/[\\/]/).pop().toLowerCase().replace(/\.(exe|cmd|bat)$/, "");
  const shell = (s) => program(typeof s === "string" ? s : process.platform === "win32" ? process.env.ComSpec || "cmd.exe" : "/bin/sh");
  const childEnv = (env, name) => {
    // A child started while handling a request is the request's, counted within it (see "Requests").
    const request = currentRequest(), counted = request === undefined ? counts : request.counts;
    const n = (counted.get(name) ?? 0) + 1;
    counted.set(name, n);
    const out = { ...(env || process.env) };
    if (out.DOPPEL_SEED === undefined || out.DOPPEL_SEED === processKey || out.DOPPEL_SEED === seed) {
      out.DOPPEL_SEED = `${request === undefined ? seed : request.key}/${name}.${n}`;
    }
    if (out.DOPPEL_STREAMS === undefined && streamsSetting !== undefined) out.DOPPEL_STREAMS = streamsSetting;
    pids?.childEnv(out);
    return out;
  };
  let starting = false;
  // withArgs: the function takes an argument list before its options. started: the program the
  // call starts, given its first argument and its options.
  const wrap = (name, withArgs, started) => {
    const real = cp[name];
    const wrapped = {
      [name](...args) {
        if (starting) return Reflect.apply(real, this, args);
        const i = withArgs && (Array.isArray(args[1]) || (args[1] == null && args.length > 1)) ? 2 : 1;
        const given = args[i];
        const isOptions = given !== null && typeof given === "object" && !Array.isArray(given);
        if (!isOptions && given != null && typeof given !== "function") return Reflect.apply(real, this, args);
        if (typeof given === "function") args.splice(i, 0, undefined);
        const options = isOptions ? given : {};
        args[i] = { ...options, env: childEnv(options.env, started(args[0], options)) };
        starting = true;
        try {
          const child = Reflect.apply(real, this, args);
          pids?.started(child);
          return child;
        } finally {
          starting = false;
        }
      },
    }[name];
    for (const key of Reflect.ownKeys(real)) {
      if (![promisify.custom, "length", "name", "prototype", "arguments", "caller"].includes(key)) {
        Object.defineProperty(wrapped, key, Object.getOwnPropertyDescriptor(real, key));
      }
    }
    cp[name] = wrapped;
  };
  const file = (f, options) => (options.shell ? shell(options.shell) : program(f));
  wrap("spawn", true, file);
  wrap("spawnSync", true, file);
  wrap("execFile", true, file);
  wrap("execFileSync", true, file);
  wrap("exec", false, (_, options) => shell(options.shell));
  wrap("execSync", false, (_, options) => shell(options.shell));
  wrap("fork", true, (_, options) => program(options.execPath || process.execPath));
  // util.promisify(exec) and (execFile) use a function Node attached to the originals, which calls
  // them directly. The same function, calling the wrappers:
  for (const name of ["exec", "execFile"]) {
    const fn = cp[name];
    Object.defineProperty(fn, promisify.custom, {
      enumerable: false, configurable: true, writable: false,
      value: (...args) => {
        let resolve, reject;
        const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
        promise.child = fn(...args, (err, stdout, stderr) => {
          if (err !== null) {
            err.stdout = stdout;
            err.stderr = stderr;
            reject(err);
          } else {
            resolve({ __proto__: null, stdout, stderr });
          }
        });
        return promise;
      },
    });
  }
}

const outbound = process.env.DOPPEL_OUTBOUND_PROXY;
let resolveSyntheticHost = (host) => host;

if (outbound) {
  // Node's fetch and http modules ignore HTTP_PROXY, so connections are caught at the socket. One to
  // a host other than this machine (or one listed in NO_PROXY) is reported to doppel's outbound
  // proxy as a CONNECT, and fails like a refused connection once the proxy has recorded it. It never
  // reaches the host, and the name is never looked up.
  //
  // A connection to a routed host:port (DOPPEL_OUTBOUND_ROUTES, a fake's stable address such as
  // doppel-fake-webhooks:80) goes to the loopback address behind it in this run instead, whatever
  // NO_PROXY says. Only the TCP destination changes: the client's bytes, its Host header included,
  // arrive as it wrote them. That holds for TLS too (https, tls.connect, http2.connect, fetch): a
  // provider's real host on port 443 (api.stripe.com:443) is routed to the run's TLS endpoint for
  // its fake, the client's handshake names the host it meant, and it verifies the certificate
  // against the root doppel tells it to trust (NODE_EXTRA_CA_CERTS). A route whose host has "*"
  // labels (*.s3.amazonaws.com:443) matches one label for each; exact routes win.
  const net = require("node:net");
  const proxy = new URL(outbound);
  const connect = net.Socket.prototype.connect;
  const bare = (host) => String(host).toLowerCase().replace(/^\[(.*)\]$/, "$1").replace(/\.$/, "");
  const appHost = bare(process.env.DOPPEL_OUTBOUND_APP_HOST ?? "");
  const routes = new Map(), patterns = [], routedHosts = new Set(), patternNames = new Set();
  for (const entry of (process.env.DOPPEL_OUTBOUND_ROUTES ?? "").split(",")) {
    const eq = entry.indexOf("=");
    if (eq < 0) continue;
    const from = entry.slice(0, eq).trim().toLowerCase(), to = entry.slice(eq + 1).trim();
    const fromColon = from.lastIndexOf(":"), toColon = to.lastIndexOf(":");
    if (fromColon < 0 || toColon < 0) continue;
    const name = bare(from.slice(0, fromColon)), port = Number(from.slice(fromColon + 1));
    const dest = { host: bare(to.slice(0, toColon)), port: Number(to.slice(toColon + 1)) };
    if (name.split(".").includes("*")) {
      patterns.push({ name, labels: name.split("."), port, dest });
      patternNames.add(name);
    } else {
      routes.set(`${name}:${port}`, dest);
      routedHosts.add(name);
    }
  }
  const route = (host, port) => {
    const exact = routes.get(`${host}:${port}`);
    if (exact) return exact;
    const labels = host.split(".");
    const p = patterns.find((p) => p.port === port && p.labels.length === labels.length &&
      p.labels.every((l, i) => labels[i] !== "" && (l === "*" || l === labels[i])));
    return p?.dest;
  };
  // Deterministic offline DNS results for routed hosts (including doppel-fake-* and enabled real
  // hosts) and app.host. Assigned from RFC 5737 TEST-NET-2/3/1 (IPv4) and RFC 3849 (IPv6) so SSRF
  // filters that block loopback, RFC1918, link-local and CGNAT pass without touching real DNS.
  // An IPv6 address always has a colon. Asking net.isIPv6 only then keeps its large regular
  // expression, which takes milliseconds to compile on first use, out of startup and out of
  // connections to names and IPv4 addresses.
  const canonIP = (raw) => {
    let h = bare(raw);
    if (h.includes(":") && net.isIPv6(h)) {
      try { h = new URL(`http://[${h}]`).hostname.slice(1, -1); } catch {}
    }
    return h;
  };
  const fnv1a = (s) => {
    let h = 0x811c9dc5;
    for (let i = 0; i < s.length; i++) h = Math.imul(h ^ s.charCodeAt(i), 16777619);
    return h >>> 0;
  };
  const pools4 = ["198.51.100.", "203.0.113.", "192.0.2."];
  const hostToSynthetic = new Map(), syntheticIPToHost = new Map();
  const usedV4 = new Set(), usedV6 = new Set();
  const assignSynthetic = (host) => {
    const existing = hostToSynthetic.get(host);
    if (existing) return existing;
    const h = fnv1a(host);
    let v4;
    for (const prefix of pools4) {
      const start = (h % 254) + 1;
      for (let i = 0; i < 254; i++) {
        const cand = prefix + (((start - 1 + i) % 254) + 1);
        if (!usedV4.has(cand)) {
          v4 = cand;
          break;
        }
      }
      if (v4) break;
    }
    if (!v4) v4 = `198.51.100.${(h % 254) + 1}`;
    usedV4.add(v4);
    let v = fnv1a("v6:" + host), v6;
    for (;;) {
      const high = v >>> 16, low = v & 0xffff;
      const raw6 = `2001:db8:d099:${high.toString(16)}:${low.toString(16)}::1`;
      // With both groups non-zero the address is already written the way a URL writes it: lower
      // case, no leading zeros, and its only run of zero groups shortened. Otherwise ask.
      const cand = high !== 0 && low !== 0 ? raw6 : canonIP(raw6);
      if (!usedV6.has(cand)) {
        v6 = cand;
        break;
      }
      v = (v + 1) >>> 0;
    }
    usedV6.add(v6);
    const entry = { v4, v6 };
    hostToSynthetic.set(host, entry);
    syntheticIPToHost.set(v4, host);
    syntheticIPToHost.set(v6, host);
    return entry;
  };
  const initialHosts = new Set([...routedHosts, ...patternNames]);
  if (appHost) initialHosts.add(appHost);
  for (const host of [...initialHosts].sort()) assignSynthetic(host);
  const syntheticFor = (host) => {
    if (!host) return undefined;
    const exact = hostToSynthetic.get(host);
    if (exact) return exact;
    const labels = host.split(".");
    const p = patterns.find((p) => p.labels.length === labels.length &&
      p.labels.every((l, i) => labels[i] !== "" && (l === "*" || l === labels[i])));
    return p ? hostToSynthetic.get(p.name) : undefined;
  };
  resolveSyntheticHost = (host) => syntheticIPToHost.get(canonIP(host)) ?? host;
  {
    const dns = require("node:dns");
    const dnsPromises = require("node:dns/promises");
    const { promisify } = require("node:util");
    const validHints = (dns.ADDRCONFIG || 0) | (dns.ALL || 0) | (dns.V4MAPPED || 0);
    const defaultOrder = () => (typeof dns.getDefaultResultOrder === "function" ? dns.getDefaultResultOrder() : "verbatim");
    const parseLookupOptions = (options, allowStringFamily) => {
      const fallbackOrder = defaultOrder() === "ipv6first" ? "ipv6first" : "ipv4first";
      if (options === undefined || options === null) return { family: 0, all: false, order: fallbackOrder };
      if (typeof options === "number") {
        return options === 0 || options === 4 || options === 6
          ? { family: options, all: false, order: fallbackOrder } : null;
      }
      if (typeof options !== "object" || Array.isArray(options)) return null;
      if (options.all != null && typeof options.all !== "boolean") return null;
      if (options.verbatim != null && typeof options.verbatim !== "boolean") return null;
      if (options.hints != null) {
        if (typeof options.hints !== "number") return null;
        const hints = options.hints >>> 0;
        if (hints !== 0 && (hints & ~validHints) !== 0) return null;
      }
      if (options.order != null && options.order !== "ipv4first" &&
          options.order !== "ipv6first" && options.order !== "verbatim") return null;
      let family = 0;
      if (options.family == null || options.family === 0) family = 0;
      else if (options.family === 4 || (allowStringFamily && options.family === "IPv4")) family = 4;
      else if (options.family === 6 || (allowStringFamily && options.family === "IPv6")) family = 6;
      else return null;
      let order;
      if (options.order != null) {
        order = options.order === "ipv6first" ? "ipv6first" : "ipv4first";
      } else if (options.verbatim === false) {
        order = "ipv4first";
      } else if (options.verbatim === true) {
        order = "verbatim";
      } else {
        order = fallbackOrder;
      }
      return {
        family,
        all: Boolean(options.all),
        order: order === "ipv6first" ? "ipv6first" : "ipv4first",
      };
    };
    const syntheticResult = (addrs, opts) => {
      if (opts.all) {
        if (opts.family === 4) return [{ address: addrs.v4, family: 4 }];
        if (opts.family === 6) return [{ address: addrs.v6, family: 6 }];
        return opts.order === "ipv6first"
          ? [{ address: addrs.v6, family: 6 }, { address: addrs.v4, family: 4 }]
          : [{ address: addrs.v4, family: 4 }, { address: addrs.v6, family: 6 }];
      }
      return (opts.family === 6 || (opts.family === 0 && opts.order === "ipv6first"))
        ? { address: addrs.v6, family: 6 }
        : { address: addrs.v4, family: 4 };
    };
    const realLookup = dns.lookup;
    const wrappedLookup = function lookup(hostname, options, callback) {
      let optsArg = options, cb = callback;
      if (typeof optsArg === "function") {
        cb = optsArg;
        optsArg = undefined;
      }
      const opts = parseLookupOptions(optsArg, true);
      const name = typeof hostname === "string" ? bare(hostname) : "";
      if (typeof cb !== "function" || name === "" || net.isIP(name) || opts === null) {
        return Reflect.apply(realLookup, this, arguments);
      }
      const addrs = syntheticFor(name);
      if (!addrs) return Reflect.apply(realLookup, this, arguments);
      const res = syntheticResult(addrs, opts);
      if (opts.all) process.nextTick(cb, null, res);
      else process.nextTick(cb, null, res.address, res.family);
    };
    for (const key of Reflect.ownKeys(realLookup)) {
      if (![promisify.custom, "length", "name", "prototype", "arguments", "caller"].includes(key)) {
        Object.defineProperty(wrappedLookup, key, Object.getOwnPropertyDescriptor(realLookup, key));
      }
    }
    dns.lookup = wrappedLookup;
    const wrapPromiseLookup = (target) => {
      const real = target.lookup;
      target.lookup = function lookup(hostname, options) {
        const opts = parseLookupOptions(options, false);
        const name = typeof hostname === "string" ? bare(hostname) : "";
        if (name === "" || net.isIP(name) || opts === null) {
          return Reflect.apply(real, this, arguments);
        }
        const addrs = syntheticFor(name);
        if (!addrs) return Reflect.apply(real, this, arguments);
        return Promise.resolve(syntheticResult(addrs, opts));
      };
    };
    wrapPromiseLookup(dnsPromises);
    if (dns.promises && dns.promises !== dnsPromises) wrapPromiseLookup(dns.promises);
  }
  const noProxy = (process.env.NO_PROXY ?? process.env.no_proxy ?? "")
    .split(",")
    .map((h) => h.trim().toLowerCase().replace(/^\*?\./, "").replace(/^\[(.*)\](:\d+)?$/, "$1").replace(/^([^:]*):\d+$/, "$1"))
    .filter(Boolean);
  const local = (host) => {
    host = host.toLowerCase().replace(/^\[(.*)\]$/, "$1").replace(/\.$/, "");
    if (host.includes(":") && net.isIPv6(host)) {
      // Canonicalize expanded loopback and IPv4-mapped IPv6 spellings. Scoped addresses may not
      // parse as URLs; those remain external and are refused below.
      try { host = new URL(`http://[${host}]`).hostname.slice(1, -1); } catch {}
    }
    if (/^::ffff:7f[0-9a-f]{2}:/.test(host)) return true;
    if (host === "localhost" || host.endsWith(".localhost") || host === "::1" || host === "::" || host === "0.0.0.0") return true;
    if (/^(::ffff:)?127\./.test(host) && net.isIP(host)) return true;
    return noProxy.some((h) => h === "*" || host === h || host.endsWith("." + h));
  };
  // A name written with a trailing dot (api.stripe.com.) would be sent as an SNI that Go's TLS
  // server, and so a fake's endpoint, refuses: RFC 6066 forbids the dot, and real servers treat
  // both spellings alike. Node sends it as written, so it is sent without.
  const tls = require("node:tls");
  const setServername = tls.TLSSocket.prototype.setServername;
  tls.TLSSocket.prototype.setServername = function (name) {
    if (typeof name === "string") name = name.replace(/\.$/, "");
    return Reflect.apply(setServername, this, [name]);
  };
  // Node 22.24+ checks Agent.hasPendingRead(socket) in onSocketNT before flushing a request. For
  // HTTPS tunneled over HTTP CONNECT, TCP is already connected (connecting === false) while the
  // TLS handshake is still running, so a fast loopback ServerHello arriving before nextTick trips
  // hasPendingRead and aborts the request with ECONNRESET / "socket hang up". Ignore pending reads
  // on TLSWrap handles until the TLS handshake finishes.
  const initTLS = tls.TLSSocket.prototype._init;
  if (typeof initTLS === "function") {
    tls.TLSSocket.prototype._init = function (...args) {
      const res = Reflect.apply(initTLS, this, args);
      const handle = this._handle;
      if (handle && typeof handle.hasPendingRead === "function") {
        const sock = this;
        const orig = handle.hasPendingRead;
        handle.hasPendingRead = function (...hargs) {
          if (sock.secureConnecting || !sock._secureEstablished) return false;
          return Reflect.apply(orig, this, hargs);
        };
      }
      return res;
    };
  }
  // firebase-admin (14.x) sends HTTP/2 requests with :scheme "https:", the URL's protocol with its
  // colon. Google's servers take it; Go's HTTP/2 server, and so a fake's TLS endpoint, resets the
  // stream (RFC 9113 8.3.1 asks for a scheme). The colon is dropped before the request is sent.
  const http2 = require("node:http2");
  const connect2 = http2.connect;
  let patched = false;
  http2.connect = function (...args) {
    const session = Reflect.apply(connect2, this, args);
    const proto = Object.getPrototypeOf(session);
    if (!patched && typeof proto?.request === "function") {
      patched = true;
      const request = proto.request;
      proto.request = function (headers, ...rest) {
        const scheme = headers?.[":scheme"];
        if (typeof scheme === "string" && scheme.endsWith(":")) headers = { ...headers, ":scheme": scheme.slice(0, -1) };
        return Reflect.apply(request, this, [headers, ...rest]);
      };
    }
    return session;
  };
  net.Socket.prototype.connect = function (...args) {
    // net.connect and tls.connect pass their arguments already normalized, as [options, callback].
    let options = Array.isArray(args[0]) ? args[0][0] : args[0];
    if (typeof options === "number" || (typeof options === "string" && /^\d+$/.test(options))) {
      options = { port: options, host: typeof args[1] === "string" ? args[1] : undefined };
    }
    if (options === null || typeof options !== "object" || options.path) {
      return connect.apply(this, args); // a Unix socket or named pipe
    }
    const rawHost = String(options.host || "localhost");
    const host = resolveSyntheticHost(rawHost);
    const routed = route(bare(host), Number(options.port));
    if (routed) {
      const callback = Array.isArray(args[0]) ? args[0][1] : args.findLast((arg) => typeof arg === "function");
      const moved = { ...options, host: routed.host, port: routed.port };
      // An IP address is never looked up, so the stable name never reaches DNS.
      delete moved.lookup;
      return Reflect.apply(connect, this, callback ? [moved, callback] : [moved]);
    }
    if ((!appHost || bare(host) !== appHost) && local(host)) return connect.apply(this, args);
    const target = host.includes(":") && net.isIPv6(host) ? `[${host}]:${options.port}` : `${host}:${options.port}`;
    // The app's stable host reaches the app only from the app's own processes (the listener
    // redirect below); here it is refused like any other host, saying what to use instead.
    const why = appHost && bare(host) === appHost
      ? `${appHost} is the app's stable address, which only the app's own processes reach; seed and scenario commands reach the app through DOPPEL_APP_URL`
      : "doppel blocks calls to hosts it doesn't fake";
    const err = new Error(`connect ECONNREFUSED ${target} (${why})`);
    Object.assign(err, { code: "ECONNREFUSED", syscall: "connect", address: host, port: Number(options.port) });
    this.connecting = true;
    const report = connect.call(new net.Socket(), { host: proxy.hostname.replace(/^\[(.*)\]$/, "$1"), port: Number(proxy.port) });
    let done = false;
    const fail = () => {
      if (done) return;
      done = true;
      report.destroy();
      this.destroy(err);
    };
    report.setTimeout(5000, fail);
    report.on("connect", () => report.write(`CONNECT ${target} HTTP/1.1\r\nHost: ${target}\r\n\r\n`));
    report.on("data", fail);
    report.on("error", fail);
    report.on("close", fail);
    return this;
  };
}

// The idle signal. Each thread of the app's Node processes connects to doppel at DOPPEL_CONTROL (a
// Unix socket, or a named pipe on Windows), and doppel asks, before it passes on each scenario
// request and at the end of a run, whether it has finished what it was doing. A thread is idle
// when none of this is pending:
//
// - a setImmediate callback not yet run;
// - a setTimeout (also from node:timers/promises) of at most 1 s, not yet run or cleared, unless
//   it is unref'd or was set by its own callback, which makes it a repeating timer;
// - an incoming HTTP request whose response hasn't closed;
// - an outgoing HTTP request (http, https, fetch) not yet complete;
// - an asynchronous fs or crypto call not yet called back, or another libuv request (such as a
//   DNS lookup) other than a socket write;
// - a child process or worker thread it started after doppel first asked, until it exits; doppel
//   counts it only until it reports for itself (a Node program with this shim), see
//   internal/appidle.
//
// What never counts: setInterval, longer and unref'd timers, open sockets (keep-alive
// connections, a database pool), servers, watchers, a worker waiting for messages, and children
// started before doppel first asked. The answer is given from a setImmediate callback, after
// microtasks have run. This changes no value the app sees; it only tells doppel when to go on.
const controlAddress = (() => {
  if (process.env.DOPPEL_CONTROL) return process.env.DOPPEL_CONTROL;
  try {
    const threads = require("node:worker_threads");
    if (!threads.isMainThread) return threads.getEnvironmentData("doppel.control");
  } catch {}
  return undefined;
})();

if (controlAddress) {
  const threads = require("node:worker_threads");
  const dc = require("node:diagnostics_channel");
  const fs = require("node:fs");
  const net = require("node:net");
  const timers = require("node:timers");
  const timersPromises = require("node:timers/promises");
  const { promisify } = require("node:util");
  // Workers learn the address even when they are given an environment of their own.
  if (threads.isMainThread) {
    try { threads.setEnvironmentData("doppel.control", controlAddress); } catch {}
  }
  const realPid = process[Symbol.for("doppel.pid")] ?? process.pid;
  const key = threads.isMainThread ? String(realPid) : `${realPid}/${threads.threadId}`;
  // The thread announces itself before it connects, which is asynchronous: an empty file
  // "thread-<key>" in DOPPEL_CONTROL_DIR, written now, as the shim loads. Until the thread has said
  // hello, doppel counts it as busy rather than finding nothing to ask (see internal/appidle). The
  // file goes when the thread exits or can't connect; doppel ignores it once the thread has said
  // hello. With doppel's wait for the app off there is no directory, and nothing is written.
  let announceDir;
  if (threads.isMainThread) {
    announceDir = process.env.DOPPEL_CONTROL_DIR;
    if (announceDir) try { threads.setEnvironmentData("doppel.controlDir", announceDir); } catch {}
  } else {
    try { announceDir = threads.getEnvironmentData("doppel.controlDir"); } catch {}
  }
  const markerOf = (k) => (announceDir ? announceDir + require("node:path").sep + "thread-" + k.replace("/", "-") : undefined);
  let marker = markerOf(key);
  if (marker !== undefined) {
    try { fs.writeFileSync(marker, ""); } catch { marker = undefined; }
  }
  const unmark = () => {
    if (marker === undefined) return;
    try { fs.unlinkSync(marker); } catch {}
    marker = undefined;
  };
  process.on("exit", unmark);
  const horizon = 1000;
  const kWork = Symbol("doppel.idle.work");
  // Work in progress: { what, ... }, described by describe() when doppel asks.
  const open = new Set();
  // Children and workers: { key, what, counted }. counted is false for those started before doppel
  // first asked this thread (part of its startup, such as a worker pool).
  const children = new Set();
  let ready = false;
  let pruneAt = 1024;
  const prune = () => {
    for (const w of open) if (w.t !== undefined && w.t._destroyed) open.delete(w);
    pruneAt = Math.max(1024, open.size * 2);
  };
  const track = (w) => {
    open.add(w);
    if (open.size > pruneAt) prune(); // timers cleared by primitive id are only found by pruning
    return w;
  };
  let wakeWait;
  const done = (w) => {
    open.delete(w);
    wakeWait?.();
  };
  // during returns a promise that settles as p does, once w is done. Returning it rather than p
  // leaves a rejection the app doesn't handle unhandled, as it was.
  const during = (p, w) => {
    if (!p || typeof p.then !== "function") return p;
    track(w);
    return p.then((v) => { done(w); return v; }, (e) => { done(w); throw e; });
  };
  const copyProps = (from, to, skip = []) => {
    for (const k of Reflect.ownKeys(from)) {
      if (![...skip, "length", "name", "prototype", "arguments", "caller"].includes(k)) {
        Object.defineProperty(to, k, Object.getOwnPropertyDescriptor(from, k));
      }
    }
  };
  const delayOf = (ms) => {
    const d = Number(ms);
    return d >= 1 && d <= 2147483647 ? d : 1; // as Node does
  };

  // Timers.
  const realSetTimeout = globalThis.setTimeout, realSetImmediate = globalThis.setImmediate;
  const realClearTimeout = globalThis.clearTimeout, realClearImmediate = globalThis.clearImmediate;
  let firing; // the callback of the counted setTimeout now running
  const setTimeout_ = {
    setTimeout(fn, ms, ...args) {
      if (typeof fn !== "function") return Reflect.apply(realSetTimeout, this, [fn, ms, ...args]);
      const delay = delayOf(ms);
      if (delay > horizon) return Reflect.apply(realSetTimeout, this, [fn, ms, ...args]);
      if (fn === firing) {
        // Set again by its own callback: a repeating timer, not counted, and still one when it
        // fires and sets itself again.
        return Reflect.apply(realSetTimeout, this, [function (...a) {
          const outer = firing;
          firing = fn;
          try { return Reflect.apply(fn, this, a); } finally { firing = outer; }
        }, ms, ...args]);
      }
      const w = { what: "timeout", fn, delay, t: undefined };
      const t = Reflect.apply(realSetTimeout, this, [function (...a) {
        done(w);
        const outer = firing;
        firing = fn;
        try { return Reflect.apply(fn, this, a); } finally { firing = outer; }
      }, ms, ...args]);
      w.t = t;
      try { t[kWork] = w; } catch {}
      track(w);
      return t;
    },
  }.setTimeout;
  const setImmediate_ = {
    setImmediate(fn, ...args) {
      if (typeof fn !== "function") return Reflect.apply(realSetImmediate, this, [fn, ...args]);
      const w = { what: "immediate", fn, t: undefined };
      const t = Reflect.apply(realSetImmediate, this, [function (...a) {
        done(w);
        return Reflect.apply(fn, this, a);
      }, ...args]);
      w.t = t;
      try { t[kWork] = w; } catch {}
      track(w);
      return t;
    },
  }.setImmediate;
  const clearing = (real) => ({
    [real.name](t) {
      const w = t?.[kWork];
      if (w !== undefined) done(w);
      return Reflect.apply(real, this, [t]);
    },
  })[real.name];
  const clearTimeout_ = clearing(realClearTimeout), clearImmediate_ = clearing(realClearImmediate);
  const promisesSetTimeout = timersPromises.setTimeout, promisesSetImmediate = timersPromises.setImmediate;
  const promisedTimeout = {
    setTimeout(ms, value, options) {
      const p = Reflect.apply(promisesSetTimeout, this, arguments);
      const delay = delayOf(ms);
      if (delay > horizon || options?.ref === false) return p;
      return during(p, { what: "timeout", delay, fn: undefined });
    },
  }.setTimeout;
  const promisedImmediate = {
    setImmediate(value, options) {
      const p = Reflect.apply(promisesSetImmediate, this, arguments);
      if (options?.ref === false) return p;
      return during(p, { what: "immediate", fn: undefined });
    },
  }.setImmediate;
  for (const [wrapped, real] of [[setTimeout_, realSetTimeout], [setImmediate_, realSetImmediate], [clearTimeout_, realClearTimeout], [clearImmediate_, realClearImmediate]]) copyProps(real, wrapped, [promisify.custom]);
  for (const [wrapped, promised] of [[setTimeout_, promisedTimeout], [setImmediate_, promisedImmediate]]) {
    Object.defineProperty(wrapped, promisify.custom, { value: promised, enumerable: false, configurable: true, writable: false });
  }
  globalThis.setTimeout = timers.setTimeout = setTimeout_;
  globalThis.setImmediate = timers.setImmediate = setImmediate_;
  globalThis.clearTimeout = timers.clearTimeout = clearTimeout_;
  globalThis.clearImmediate = timers.clearImmediate = clearImmediate_;
  timersPromises.setTimeout = promisedTimeout;
  timersPromises.setImmediate = promisedImmediate;

  // Asynchronous calls with a callback, in modules where each has a synchronous twin: fs and crypto.
  // fs streams call the module's functions, so their reads and writes count too.
  const withCallbacks = (mod, prefix, skip) => {
    for (const n of Object.keys(mod)) {
      const real = mod[n];
      if (typeof real !== "function" || n.endsWith("Sync") || typeof mod[n + "Sync"] !== "function" || skip.includes(n)) continue;
      const what = prefix + n;
      const wrapped = {
        [n](...args) {
          const last = args.length - 1, callback = args[last];
          if (typeof callback !== "function") return Reflect.apply(real, this, args);
          const w = track({ what });
          args[last] = function (...r) {
            done(w);
            return Reflect.apply(callback, this, r);
          };
          try {
            return Reflect.apply(real, this, args);
          } catch (e) {
            done(w);
            throw e;
          }
        },
      }[n];
      copyProps(real, wrapped);
      mod[n] = wrapped;
    }
  };
  withCallbacks(fs, "fs.", []);
  withCallbacks(crypto, "crypto.", ["randomFill", "randomBytes", "randomInt"]);
  // fs.promises, and the methods of the FileHandle its open gives, once one has been opened.
  let handles = false;
  const wrapHandles = (h) => {
    const proto = h !== null && typeof h === "object" ? Object.getPrototypeOf(h) : undefined;
    if (handles || !proto) return;
    handles = true;
    for (const n of ["appendFile", "chmod", "chown", "close", "datasync", "read", "readFile", "readv", "stat", "sync", "truncate", "utimes", "write", "writeFile", "writev"]) {
      const real = proto[n];
      if (typeof real !== "function") continue;
      const what = "FileHandle." + n;
      proto[n] = { [n](...args) { return during(Reflect.apply(real, this, args), { what }); } }[n];
    }
  };
  const fsp = fs.promises;
  for (const n of Object.keys(fsp)) {
    const real = fsp[n];
    if (typeof real !== "function" || n === "watch" || n === "glob") continue;
    const what = "fs.promises." + n;
    fsp[n] = n === "open"
      ? { [n](...args) { return during(Reflect.apply(real, this, args), { what }).then((h) => { wrapHandles(h); return h; }); } }[n]
      : { [n](...args) { return during(Reflect.apply(real, this, args), { what }); } }[n];
    copyProps(real, fsp[n]);
  }

  // HTTP, through Node's diagnostics channels: incoming requests until their response closes, and
  // outgoing ones (http, https, and fetch through undici) until they complete or fail. A 101
  // (an upgrade to a WebSocket) completes the request.
  dc.subscribe("http.server.request.start", ({ request, response }) => {
    const w = track({ what: "incoming", req: request });
    response.once("close", () => done(w));
  });
  dc.subscribe("http.client.request.start", ({ request }) => {
    const w = track({ what: "outgoing", req: request });
    try { request[kWork] = w; } catch {}
    request.once("close", () => done(w));
  });
  dc.subscribe("http.client.response.finish", ({ request, response }) => {
    if (response?.statusCode === 101 && request?.[kWork] !== undefined) done(request[kWork]);
  });
  const fetches = new WeakMap();
  const fetched = ({ request }) => {
    const w = fetches.get(request);
    if (w !== undefined) {
      fetches.delete(request);
      done(w);
    }
  };
  dc.subscribe("undici:request:create", ({ request }) => { fetches.set(request, track({ what: "fetch", req: request })); });
  dc.subscribe("undici:request:trailers", fetched);
  dc.subscribe("undici:request:error", fetched);
  dc.subscribe("undici:request:headers", (m) => { if (m.response?.statusCode === 101) fetched(m); });

  // Children and workers.
  const ChildProcess = require("node:child_process").ChildProcess;
  const spawn = ChildProcess.prototype.spawn;
  ChildProcess.prototype.spawn = function (options) {
    const result = Reflect.apply(spawn, this, arguments);
    const pid = this.pid;
    if (typeof pid === "number") {
      const file = String(options?.file ?? "").split(/[\\/]/).pop();
      const c = { key: String(pid), what: `child process ${file} (pid ${pid})`, counted: ready };
      children.add(c);
      this.once("close", () => children.delete(c));
    }
    return result;
  };
  const RealWorker = threads.Worker;
  if (typeof RealWorker === "function") {
    threads.Worker = class Worker extends RealWorker {
      constructor(...args) {
        super(...args);
        const c = { key: `${realPid}/${this.threadId}`, what: `worker thread ${this.threadId}`, counted: ready };
        children.add(c);
        this.once("exit", () => {
          children.delete(c);
          // A worker that ended without running its own exit handlers (terminated) leaves its
          // announcement; its process lives on, so remove it here.
          const m = markerOf(c.key);
          if (m !== undefined) try { fs.unlinkSync(m); } catch {}
        });
      }
    };
  }

  // Other libuv requests in flight, such as DNS lookups. Socket writes are left out: they belong
  // to a request counted above, or to a connection that stays open. So are file system requests,
  // counted by call above (and still listed while the promise they resolved runs its callbacks).
  const writes = new Set(["WriteWrap", "ShutdownWrap", "SendWrap", "FSReqCallback", "FSReqPromise", "FileHandleCloseReq"]);
  const requests = () => {
    try {
      return (process._getActiveRequests?.() ?? []).map((r) => r?.constructor?.name ?? "request").filter((n) => !writes.has(n));
    } catch {
      return [];
    }
  };
  const counts = (w) => w.t === undefined || (!w.t._destroyed && (typeof w.t.hasRef !== "function" || w.t.hasRef()));
  const pendingWork = () => {
    prune();
    const out = [];
    for (const w of open) if (counts(w)) out.push(w);
    return out;
  };
  const busy = () => {
    for (const w of open) {
      if (w.t !== undefined && w.t._destroyed) open.delete(w);
      else if (counts(w)) return true;
    }
    return requests().length > 0;
  };
  const clip = (s) => { s = String(s ?? ""); return s.length > 120 ? s.slice(0, 117) + "..." : s; };
  const fnName = (fn) => (fn && fn.name) || "anonymous";
  const describe = (w) => {
    const r = w.req;
    switch (w.what) {
      case "timeout": return w.fn ? `setTimeout ${w.delay} ms (${fnName(w.fn)})` : `timers/promises setTimeout ${w.delay} ms`;
      case "immediate": return w.fn ? `setImmediate (${fnName(w.fn)})` : "timers/promises setImmediate";
      case "incoming": return `incoming request ${r.method} ${clip(r.url)}`;
      case "outgoing": return `outgoing request ${r.method} ${r.protocol ?? "http:"}//${r.getHeader?.("host") ?? r.host ?? ""}${clip(r.path)}`;
      case "fetch": return `fetch ${r.method} ${r.origin ?? ""}${clip(r.path)}`;
      default: return w.what;
    }
  };
  const childList = () => [...children].filter((c) => c.counted).map(({ key, what }) => ({ key, what }));
  const status = () => ({
    pending: [...pendingWork().map(describe), ...requests().map((n) => `libuv request ${n}`)],
    children: childList(),
  });
  Object.defineProperty(process, Symbol.for("doppel.idle"), { value: status });

  // The conversation with doppel, one JSON object per line. doppel says {"op":"wait","id":n} and
  // the thread answers {"id":n,"idle":true,"children":[...]} once it is idle; {"op":"status"} is
  // answered at once, with what is pending.
  let sock;
  const send = (m) => { try { sock?.write(JSON.stringify(m) + "\n"); } catch {} };
  const waits = [];
  let scheduled = false;
  let pollTimer;
  const clearPoll = () => {
    if (pollTimer === undefined) return;
    realClearTimeout(pollTimer);
    pollTimer = undefined;
  };
  const check = () => {
    clearPoll();
    scheduled = false;
    if (waits.length === 0) return;
    if (busy()) {
      scheduled = true;
      pollTimer = realSetTimeout(() => { pollTimer = undefined; scheduled = false; schedule(); }, 1).unref();
      return;
    }
    const kids = childList();
    for (const id of waits.splice(0)) send({ id, idle: true, children: kids });
  };
  const schedule = () => {
    if (scheduled) return;
    scheduled = true;
    realSetImmediate(check);
  };
  wakeWait = () => {
    // Let check scan the work once after this batch of callbacks. Scanning
    // here as each item finishes can make draining a batch quadratic.
    if (pollTimer === undefined) return;
    clearPoll();
    scheduled = false;
    schedule();
  };
  const handle = (msg) => {
    if (msg.op === "flush") {
      // doppel is about to stop the process: write the compile cache's new entries, then answer.
      try { flushCompileCache?.(); } catch {}
      send({ id: msg.id, idle: true });
      return;
    }
    ready = true;
    if (msg.op === "wait") {
      waits.push(msg.id);
      schedule();
    } else if (msg.op === "status") {
      const s = status();
      send({ id: msg.id, idle: s.pending.length === 0, ...s });
    }
  };
  try {
    sock = net.connect({ path: controlAddress });
    sock.unref();
    sock.setEncoding("utf8");
    const resetWaiter = () => {
      waits.length = 0;
      clearPoll();
      scheduled = false;
    };
    sock.on("error", () => { sock = undefined; resetWaiter(); unmark(); });
    sock.on("close", () => { sock = undefined; resetWaiter(); });
    let buf = "";
    sock.on("data", (d) => {
      buf += d;
      for (let i; (i = buf.indexOf("\n")) >= 0;) {
        const line = buf.slice(0, i);
        buf = buf.slice(i + 1);
        try { handle(JSON.parse(line)); } catch {}
      }
    });
    send({ hello: key });
  } catch {
    sock = undefined;
  }
}

syncBuiltinESMExports();

// Only app processes receive the socket. Redirect just their designated app listener;
// unrelated listeners keep their normal behavior. Support Node's positional and options forms.
if (process.env.DOPPEL_APP_SOCKET && process.env.DOPPEL_PORT) {
  const net = require("node:net");
  const listen = net.Server.prototype.listen;
  net.Server.prototype.listen = function (...args) {
    const first = args[0];
    const port = typeof first === "object" && first !== null ? first.port : first;
    if (String(port) === process.env.DOPPEL_PORT) {
      const callback = args.findLast(arg => typeof arg === "function");
      const options = { ...(typeof first === "object" ? first : {}), path: process.env.DOPPEL_APP_SOCKET };
      delete options.port;
      delete options.host;
      args = callback ? [options, callback] : [options];
    }
    return Reflect.apply(listen, this, args);
  };
  // The app still knows its URL as DOPPEL_APP_URL (127.0.0.1:DOPPEL_PORT), so connections it makes
  // to its own port go to the socket too: an app can call its own API. So do connections to its
  // stable host on port 80 (app.host, DOPPEL_APP_PUBLIC_URL), when it has one.
  const connect = net.Socket.prototype.connect;
  const loopback = (host) => !host || host === "localhost" || host === "::1" || host === "[::1]" || /^127\./.test(host);
  const stableHost = String(process.env.DOPPEL_OUTBOUND_APP_HOST ?? "").toLowerCase();
  const stable = (options) => stableHost !== "" && Number(options.port) === 80 &&
    String(resolveSyntheticHost(options.host ?? "")).toLowerCase().replace(/^\[(.*)\]$/, "$1").replace(/\.$/, "") === stableHost;
  net.Socket.prototype.connect = function (...args) {
    let options = Array.isArray(args[0]) ? args[0][0] : args[0];
    let callback = Array.isArray(args[0]) ? args[0][1] : args.findLast((arg) => typeof arg === "function");
    if (typeof options === "number" || (typeof options === "string" && /^\d+$/.test(options))) {
      options = { port: options, host: typeof args[1] === "string" ? args[1] : undefined };
    }
    if (options === null || typeof options !== "object" || options.path ||
        !((String(options.port) === process.env.DOPPEL_PORT && loopback(options.host)) || stable(options))) {
      return Reflect.apply(connect, this, args);
    }
    const moved = { ...options, path: process.env.DOPPEL_APP_SOCKET };
    for (const key of ["port", "host", "localAddress", "localPort", "family", "lookup", "autoSelectFamily"]) delete moved[key];
    return Reflect.apply(connect, this, callback ? [moved, callback] : [moved]);
  };
}
