// Synthetic realtime app using Node stdlib only:
// - Engine.IO v4 / Socket.IO v4 HTTP long-polling with volatile sid/t, variable coalescing,
//   timing-dependent ping/pong/noop keepalives, and jittered telemetry payloads.
// - SSE (/events) with variable keepalive comments, volatile event ids, and a reconnect.
// - Concurrent static assets (/assets/*) with nondeterministic response arrival order.
// - Deterministic mutating POST endpoints (/api/actions/*).
import { createHash } from "node:crypto";
import { createServer } from "node:http";
import { DatabaseSync } from "node:sqlite";

const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec("CREATE TABLE IF NOT EXISTS actions (id INTEGER PRIMARY KEY AUTOINCREMENT, step TEXT NOT NULL, created_at TEXT NOT NULL)");

const realPid = process[Symbol.for("doppel.pid")] ?? process.pid;
let entropyCounter = 0;

function entropyHex(tag) {
  entropyCounter++;
  return createHash("sha256")
    .update(`${realPid}:${process.env.PORT ?? ""}:${process.hrtime.bigint()}:${entropyCounter}:${tag}`)
    .digest("hex");
}

function entropyInt(tag, mod) {
  return parseInt(entropyHex(tag).slice(0, 8), 16) % mod;
}

function jitterPing(tag) {
  return Number((10 + (entropyInt(tag, 90000) / 1000)).toFixed(3));
}

function jitterTime(tag) {
  const offsetMs = entropyInt(tag, 86400000);
  return new Date(Date.UTC(2026, 4, 1, 0, 0, 0) + offsetMs).toISOString();
}

// Mutation markers for e2e tests:
const HEARTBEAT_STATUS = 1;
const HEARTBEAT_EVENT_NAME = "heartbeat";
const INCLUDE_UPTIME_EVENT = true;
const EXTRA_SOCKET_EVENT = false;
const SOCKET_ERROR_ON_POLL = false;
const SSE_STATUS_VALUE = "up";
const APP_JS_BODY = 'export const appVersion = "1.0.0";\nconsole.log("realtime app ready");\n';

const ASSETS = {
  "/assets/app.js": { type: "application/javascript; charset=utf-8", body: APP_JS_BODY },
  "/assets/app.css": { type: "text/css; charset=utf-8", body: "body { font-family: sans-serif; margin: 0; }\n" },
  "/assets/logo.svg": { type: "image/svg+xml", body: '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><circle cx="8" cy="8" r="6"/></svg>\n' },
  "/assets/vendor.js": { type: "application/javascript; charset=utf-8", body: 'export const vendor = "stdlib";\n' },
  "/assets/chunks.js": { type: "application/javascript; charset=utf-8", body: 'export const chunks = [1, 2, 3];\n' },
  "/assets/theme.css": { type: "text/css; charset=utf-8", body: ":root { --accent: #22c55e; }\n" },
};

// Assign a run-specific permutation of delays so concurrent fetches arrive in varying order.
const assetPaths = Object.keys(ASSETS);
const assetDelays = new Map();
{
  const order = [...assetPaths];
  for (let i = order.length - 1; i > 0; i--) {
    const j = entropyInt(`asset-shuffle-${i}`, i + 1);
    [order[i], order[j]] = [order[j], order[i]];
  }
  order.forEach((p, idx) => assetDelays.set(p, (idx + 1) * 4));
}

const sessions = new Map();

function buildSocketSession() {
  const eioSid = entropyHex("eio-sid").slice(0, 20);
  const sioSid = entropyHex("sio-sid").slice(0, 20);
  const packets = [
    `40${JSON.stringify({ sid: sioSid })}`,
    `42${JSON.stringify(["info", { version: "1.23.0", primaryBaseURL: "http://localhost" }])}`,
    `42${JSON.stringify([
      "monitorList",
      [
        { id: 1, name: "API", url: "https://api.example.test", active: true },
        { id: 2, name: "Web", url: "https://web.example.test", active: true },
      ],
    ])}`,
    `42${JSON.stringify([
      HEARTBEAT_EVENT_NAME,
      { id: 1, status: HEARTBEAT_STATUS, ping: jitterPing("hb1"), time: jitterTime("hb1") },
    ])}`,
    `42${JSON.stringify([
      HEARTBEAT_EVENT_NAME,
      { id: 2, status: 1, ping: jitterPing("hb2"), time: jitterTime("hb2") },
    ])}`,
    `42${JSON.stringify(["avgPing", { id: 1, ping: jitterPing("avg1") }])}`,
  ];
  if (INCLUDE_UPTIME_EVENT) {
    packets.push(`42${JSON.stringify(["uptime", { id: 1, ratio: 0.998 }])}`);
  }
  if (EXTRA_SOCKET_EVENT) {
    packets.push(`42${JSON.stringify(["alert", { id: 1, level: "warn" }])}`);
  }

  // Interleave timing-dependent ping (2) and noop (6) packets across polls,
  // ensuring at most one keepalive packet between consecutive data packets.
  const queue = [];
  for (let i = 0; i < packets.length; i++) {
    if (i > 0 && entropyInt(`pre-keepalive-${i}`, 2) === 0) {
      queue.push(entropyInt(`ka-kind-${i}`, 2) === 0 ? "2" : "6");
    }
    queue.push(packets[i]);
  }
  const extraPingPos = 1 + entropyInt("extra-ping-pos", Math.max(1, queue.length - 1));
  if (queue[extraPingPos] !== "2" && queue[extraPingPos - 1] !== "2") {
    queue.splice(extraPingPos, 0, "2");
  }
  // Group packets into variable-sized \x1e-coalesced polls.
  const polls = [];
  let idx = 0;
  while (idx < queue.length) {
    const batchSize = 1 + entropyInt(`batch-${idx}`, 3);
    polls.push(queue.slice(idx, idx + batchSize).join("\x1e"));
    idx += batchSize;
  }
  const trailingNoops = 1 + entropyInt("trailing-noops", 3);
  for (let i = 0; i < trailingNoops; i++) {
    polls.push(i % 2 === 0 ? "2" : "6");
  }

  const session = { eioSid, sioSid, polls, pollIndex: 0 };
  sessions.set(eioSid, session);
  return session;
}

const sseSplit = true;
const sseIdBase = 1000 + entropyInt("sse-id-base", 50000);
let sseCallCount = 0;

function buildSSEChunk(part) {
  const lines = [];
  const leadingComments = 1 + entropyInt(`sse-ka-lead-${part}`, 3);
  for (let i = 0; i < leadingComments; i++) {
    lines.push(`: keepalive ${entropyHex(`ka-${part}-${i}`).slice(0, 6)}`);
    lines.push("");
  }
  const statusPayload = JSON.stringify({
    monitorId: 1,
    status: SSE_STATUS_VALUE,
    ping: jitterPing("sse-ping"),
    checkedAt: jitterTime("sse-time"),
  });
  const summaryPayload = JSON.stringify({ type: "summary", total: 2, up: 2 });

  const emitStatus = () => {
    lines.push(`id: ${sseIdBase + 1}`);
    lines.push("event: status");
    if (entropyInt("sse-multiline", 2) === 0) {
      lines.push(`data: ${statusPayload}`);
    } else {
      const pretty = JSON.stringify(JSON.parse(statusPayload), null, 2).split("\n");
      for (const pl of pretty) {
        lines.push(`data: ${pl}`);
      }
    }
    lines.push("");
  };
  const emitSummary = () => {
    lines.push(`: heartbeat ${entropyInt("sse-hb", 9999)}`);
    lines.push("");
    lines.push(`id: ${sseIdBase + 2}`);
    lines.push(`data: ${summaryPayload}`);
    lines.push("");
  };

  if (part === 0) {
    emitStatus();
    if (!sseSplit) {
      emitSummary();
    }
  } else {
    emitSummary();
  }
  lines.push(": keepalive end");
  lines.push("");
  return lines.join("\n");
}

function send(res, status, contentType, body) {
  res.writeHead(status, {
    "Content-Type": contentType,
    "Cache-Control": "no-cache",
  });
  res.end(body);
}

async function readBody(req) {
  let body = "";
  for await (const chunk of req) body += chunk;
  return body;
}

createServer(async (req, res) => {
  const url = new URL(req.url, "http://app");

  if (url.pathname === "/health") {
    return send(res, 200, "text/plain", "ok");
  }

  if (url.pathname === "/socket.io/") {
    const eio = url.searchParams.get("EIO");
    const transport = url.searchParams.get("transport");
    const sid = url.searchParams.get("sid");

    if (eio !== "4" || transport !== "polling") {
      return send(res, 400, "application/json", JSON.stringify({ code: 0, message: "Transport unknown" }));
    }

    if (req.method === "GET" && !sid) {
      const session = buildSocketSession();
      const open = `0${JSON.stringify({
        sid: session.eioSid,
        upgrades: ["websocket"],
        pingInterval: 25000,
        pingTimeout: 20000,
        maxPayload: 1000000,
      })}`;
      return send(res, 200, "text/plain; charset=UTF-8", open);
    }

    const session = sessions.get(sid);
    if (!session) {
      return send(res, 400, "application/json", JSON.stringify({ code: 1, message: "Session ID unknown" }));
    }

    if (req.method === "POST") {
      await readBody(req);
      return send(res, 200, "text/html", "ok");
    }

    if (req.method === "GET") {
      if (SOCKET_ERROR_ON_POLL && session.pollIndex === 1) {
        return send(res, 500, "application/json", JSON.stringify({ error: "socket poll failed" }));
      }
      const payload = session.pollIndex < session.polls.length ? session.polls[session.pollIndex++] : "6";
      return send(res, 200, "text/plain; charset=UTF-8", payload);
    }
  }

  if (url.pathname === "/events" && req.method === "GET") {
    const part = sseCallCount++;
    if (part === 0 || (sseSplit && part === 1)) {
      const body = buildSSEChunk(part);
      res.writeHead(200, {
        "Content-Type": "text/event-stream; charset=utf-8",
        "Cache-Control": "no-cache",
        "X-SSE-More": sseSplit && part === 0 ? "1" : "0",
      });
      return res.end(body);
    }
    return send(res, 200, "text/event-stream; charset=utf-8", ": keepalive empty\n\n");
  }

  if (ASSETS[url.pathname] && (req.method === "GET" || req.method === "HEAD")) {
    const asset = ASSETS[url.pathname];
    const delay = assetDelays.get(url.pathname) ?? 0;
    await new Promise((resolve) => setTimeout(resolve, delay));
    res.writeHead(200, {
      "Content-Type": asset.type,
      "Cache-Control": "public, max-age=31536000, immutable",
    });
    return res.end(req.method === "HEAD" ? undefined : asset.body);
  }

  if (url.pathname === "/api/actions/a" && req.method === "POST") {
    const body = JSON.parse(await readBody(req));
    db.prepare("INSERT INTO actions (step, created_at) VALUES (?, ?)").run(body.step, new Date().toISOString());
    return send(res, 200, "application/json", JSON.stringify({ ok: true, step: body.step }));
  }

  if (url.pathname === "/api/actions/b" && req.method === "POST") {
    const body = JSON.parse(await readBody(req));
    db.prepare("INSERT INTO actions (step, created_at) VALUES (?, ?)").run(body.step, new Date().toISOString());
    return send(res, 200, "application/json", JSON.stringify({ ok: true, step: body.step }));
  }

  return send(res, 404, "application/json", JSON.stringify({ error: "not found" }));
}).listen(Number(process.env.PORT));
