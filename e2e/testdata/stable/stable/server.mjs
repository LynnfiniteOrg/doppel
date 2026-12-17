// A small app that delivers webhooks to targets stored in its database, the way Ghost does. Every
// delivery to a target goes out several ways (fetch, node:http, a raw socket, and a Go client that
// honors HTTP_PROXY when GO_CLIENT names one), and the app keeps the URL the fake hands back.
import http, { createServer } from "node:http";
import net from "node:net";
import { execFileSync } from "node:child_process";
import { openDb } from "./common.mjs";

const db = openDb();
const AUTH = "Bearer probe";
const EVENT = "booking.created";
const headers = { Authorization: AUTH, "Content-Type": "application/json" };

async function viaFetch(url, body) {
  const res = await fetch(url, { method: "POST", headers, body });
  return { status: res.status, json: await res.json() };
}

function viaHttp(url, body) {
  return new Promise((resolve, reject) => {
    const req = http.request(url, { method: "POST", headers }, (res) => {
      let b = "";
      res.on("data", (d) => (b += d));
      res.on("end", () => resolve({ status: res.statusCode, json: JSON.parse(b) }));
    });
    req.on("error", reject);
    req.end(body);
  });
}

function viaNet(url, body) {
  const u = new URL(url);
  return new Promise((resolve, reject) => {
    const s = net.connect(Number(u.port || 80), u.hostname);
    let data = "";
    s.on("connect", () => s.write(
      `POST ${u.pathname} HTTP/1.1\r\nHost: ${u.host}\r\nAuthorization: ${AUTH}\r\nContent-Type: application/json\r\n` +
      `Content-Length: ${Buffer.byteLength(body)}\r\nConnection: close\r\n\r\n${body}`));
    s.on("data", (d) => (data += d));
    s.on("end", () => {
      // The fake answers with a Content-Length, so everything after the headers is the JSON body.
      resolve({ status: Number(data.split(" ")[1]), json: JSON.parse(data.slice(data.indexOf("\r\n\r\n") + 4)) });
    });
    s.on("error", reject);
  });
}

function viaGo(url, body) {
  const out = execFileSync(process.env.GO_CLIENT, [url, body], { encoding: "utf8" });
  const nl = out.indexOf("\n");
  return { status: Number(out.slice(0, nl)), json: JSON.parse(out.slice(nl + 1)) };
}

async function deliver(target, event) {
  const ways = { fetch: viaFetch, http: viaHttp, net: viaNet };
  if (process.env.GO_CLIENT) ways.go = viaGo;
  const body = JSON.stringify({ event, target: target.id });
  const out = [];
  for (const [via, send] of Object.entries(ways)) {
    const { status, json } = await send(target.url, body);
    db.prepare("INSERT INTO deliveries (target_id, event, via, status, host, n, self) VALUES (?, ?, ?, ?, ?, ?, ?)")
      .run(target.id, event, via, status, json.host, json.n, json.self);
    out.push({ via, status, host: json.host, n: json.n, self: json.self });
  }
  return out;
}

async function handle(req, body) {
  if (req.method === "GET" && req.url === "/health") return { ok: true };
  if (req.method === "POST" && req.url === "/targets") {
    const { url } = JSON.parse(body);
    const { lastInsertRowid } = db.prepare("INSERT INTO targets (url, source) VALUES (?, 'admin')").run(url);
    const target = db.prepare("SELECT * FROM targets WHERE id = ?").get(lastInsertRowid);
    return { target, deliveries: await deliver(target, "ping") };
  }
  if (req.method === "POST" && req.url === "/deliver") {
    const out = [];
    for (const target of db.prepare("SELECT * FROM targets WHERE source = 'admin' ORDER BY id").all()) {
      const deliveries = await deliver(target, EVENT);
      // The app keeps the URL the fake handed back, as it would an incoming-webhook URL from an
      // OAuth response.
      db.prepare("INSERT INTO targets (url, source) VALUES (?, 'fake')").run(deliveries[0].self);
      out.push({ target: target.url, deliveries });
    }
    // A request without credentials is a stray to the fake, by the stable name as by the port.
    const first = db.prepare("SELECT url FROM targets ORDER BY id LIMIT 1").get().url;
    const stray = await fetch(first, { method: "POST", body: "{}" });
    return { out, stray: stray.status };
  }
  return null;
}

createServer((req, res) => {
  let body = "";
  req.on("data", (d) => (body += d));
  req.on("end", async () => {
    try {
      const out = await handle(req, body);
      res.writeHead(out ? 200 : 404, { "Content-Type": "application/json" });
      res.end(JSON.stringify(out ?? { error: "not found" }));
    } catch (e) {
      res.writeHead(500, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ error: String(e?.cause ?? e) }));
    }
  });
}).listen(Number(process.env.PORT), "127.0.0.1");
