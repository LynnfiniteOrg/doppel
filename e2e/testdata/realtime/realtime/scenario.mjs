// Scenario exercising concurrent static assets, Engine.IO v4 / Socket.IO v4 polling,
// SSE streaming, and deterministic mutating POST actions.
import { createHash } from "node:crypto";

const APP = process.env.APP_URL;
const realPid = process[Symbol.for("doppel.pid")] ?? process.pid;
let seq = 0;

function randToken() {
  seq++;
  return createHash("sha256")
    .update(`${realPid}:${process.hrtime.bigint()}:${seq}`)
    .digest("hex")
    .slice(0, 7);
}

// Mutation markers for e2e tests:
const SWAP_MUTATING_POSTS = false;
const EXTRA_MALFORMED_EIO = false;

async function fetchAssets() {
  const paths = [
    "/assets/app.js",
    "/assets/app.css",
    "/assets/logo.svg",
    "/assets/vendor.js",
    "/assets/chunks.js",
    "/assets/theme.css",
  ];
  await Promise.all(
    paths.map(async (p) => {
      const res = await fetch(APP + p);
      if (!res.ok) throw new Error(`asset ${p}: ${res.status}`);
      await res.text();
    }),
  );
}

async function runSocketIO() {
  // 1. Handshake
  const hsRes = await fetch(`${APP}/socket.io/?EIO=4&transport=polling&t=${randToken()}`);
  if (!hsRes.ok) throw new Error(`handshake failed: ${hsRes.status}`);
  const hsBody = await hsRes.text();
  const hs = JSON.parse(hsBody.slice(1));
  const sid = hs.sid;

  // 2. Namespace connect POST
  const connRes = await fetch(`${APP}/socket.io/?EIO=4&transport=polling&t=${randToken()}&sid=${sid}`, {
    method: "POST",
    headers: { "Content-Type": "text/plain;charset=UTF-8" },
    body: "40",
  });
  if (!connRes.ok) throw new Error(`connect failed: ${connRes.status}`);
  await connRes.text();

  // 3. Poll until server finishes delivering queued events + trailing keepalives
  let subscribed = false;
  let idlePolls = 0;
  for (let i = 0; i < 20; i++) {
    const pollRes = await fetch(`${APP}/socket.io/?EIO=4&transport=polling&t=${randToken()}&sid=${sid}`);
    const body = await pollRes.text();
    if (!pollRes.ok) {
      // Allow server 500 error to be recorded by proxy without failing scenario exit code
      // so doppel diff itself catches the HTTP 500 response!
      break;
    }
    const packets = body.split("\x1e");
    let sawPing = false;
    let sawData = false;
    for (const pkt of packets) {
      if (pkt === "2") sawPing = true;
      if (pkt.startsWith("4")) sawData = true;
    }
    if (!subscribed) {
      subscribed = true;
      const upload = sawPing ? `3\x1e42["subscribe",{"room":"monitors"}]` : `42["subscribe",{"room":"monitors"}]`;
      const upRes = await fetch(`${APP}/socket.io/?EIO=4&transport=polling&t=${randToken()}&sid=${sid}`, {
        method: "POST",
        headers: { "Content-Type": "text/plain;charset=UTF-8" },
        body: upload,
      });
      await upRes.text();
    } else if (sawPing) {
      const pongRes = await fetch(`${APP}/socket.io/?EIO=4&transport=polling&t=${randToken()}&sid=${sid}`, {
        method: "POST",
        headers: { "Content-Type": "text/plain;charset=UTF-8" },
        body: "3",
      });
      await pongRes.text();
    }
    if (sawData) {
      idlePolls = 0;
    } else {
      idlePolls++;
      if (idlePolls >= 3) break;
    }
  }

  if (EXTRA_MALFORMED_EIO) {
    const badRes = await fetch(`${APP}/socket.io/?EIO=99&transport=polling&t=fixed`);
    await badRes.text();
  }
}

async function runSSE() {
  const res1 = await fetch(`${APP}/events`, { headers: { Accept: "text/event-stream" } });
  if (!res1.ok) throw new Error(`sse 1 failed: ${res1.status}`);
  await res1.text();
  if (res1.headers.get("x-sse-more") === "1") {
    const res2 = await fetch(`${APP}/events`, { headers: { Accept: "text/event-stream" } });
    if (!res2.ok) throw new Error(`sse 2 failed: ${res2.status}`);
    await res2.text();
  }
}

async function runMutatingActions() {
  const steps = SWAP_MUTATING_POSTS ? ["b", "a"] : ["a", "b"];
  for (const step of steps) {
    const res = await fetch(`${APP}/api/actions/${step}`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ step }),
    });
    if (!res.ok) throw new Error(`action ${step}: ${res.status}`);
    await res.text();
  }
}

// Run concurrent assets + realtime + SSE, then deterministic mutating actions.
await Promise.all([fetchAssets(), runSocketIO(), runSSE()]);
await runMutatingActions();
console.log("realtime scenario ok");
