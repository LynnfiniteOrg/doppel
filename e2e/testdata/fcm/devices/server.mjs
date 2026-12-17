// A small app that keeps its users' device tokens and announces bookings through Firebase Cloud
// Messaging's HTTP v1 API, speaking it with Node's crypto and fetch as firebase-admin does: a
// service account JWT exchanged at the token_uri for an access token, then messages:send. New
// devices join the bookings topic through the Instance ID API. It deletes a token FCM says is
// unregistered and retries a send that hit a quota.
import { createServer } from "node:http";
import crypto from "node:crypto";
import { DatabaseSync } from "node:sqlite";

const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec(`
  CREATE TABLE IF NOT EXISTS devices (id INTEGER PRIMARY KEY, device TEXT NOT NULL, token TEXT NOT NULL UNIQUE);
  CREATE TABLE IF NOT EXISTS deliveries (id INTEGER PRIMARY KEY, booking INTEGER, target TEXT, status INTEGER, attempts INTEGER, name TEXT, error TEXT);
`);

const sa = JSON.parse(process.env.FCM_SERVICE_ACCOUNT);
const FCM = process.env.FCM_URL;
const b64 = (v) => Buffer.from(typeof v === "string" ? v : JSON.stringify(v)).toString("base64url");

let accessToken;
async function token() {
  if (accessToken) return accessToken;
  const now = Math.floor(Date.now() / 1000);
  const input = b64({ alg: "RS256", typ: "JWT", kid: sa.private_key_id }) + "." +
    b64({ iss: sa.client_email, scope: "https://www.googleapis.com/auth/firebase.messaging", aud: sa.token_uri, iat: now, exp: now + 3600 });
  const assertion = input + "." + crypto.sign("sha256", Buffer.from(input), sa.private_key).toString("base64url");
  const res = await fetch(sa.token_uri, {
    method: "POST", headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({ grant_type: "urn:ietf:params:oauth:grant-type:jwt-bearer", assertion }),
  });
  const json = await res.json();
  if (!res.ok) throw new Error(`token: ${res.status} ${JSON.stringify(json)}`);
  return (accessToken = json.access_token);
}

async function joinTopic(tok) {
  const res = await fetch(FCM + "/iid/v1:batchAdd", {
    method: "POST",
    headers: { "Content-Type": "application/json", Authorization: `Bearer ${await token()}`, access_token_auth: "true" },
    body: JSON.stringify({ to: "/topics/bookings", registration_tokens: [tok] }),
  });
  const json = await res.json();
  if (!res.ok || json.results[0].error) throw new Error(`batchAdd: ${res.status} ${JSON.stringify(json)}`);
}

const fcmCode = (json) => (json.error?.details ?? []).find((d) => d["@type"] === "type.googleapis.com/google.firebase.fcm.v1.FcmError")?.errorCode ?? json.error?.status;

async function send(target, booking) {
  const message = {
    ...target,
    notification: { title: "Booking confirmed", body: `${booking.room} at ${booking.at}` },
    data: { booking: String(booking.id) },
    android: { priority: "high", ttl: "3600s" },
  };
  let res, json, attempts = 0;
  do {
    attempts++;
    res = await fetch(`${FCM}/v1/projects/${sa.project_id}/messages:send`, {
      method: "POST", headers: { "Content-Type": "application/json", Authorization: `Bearer ${await token()}` },
      body: JSON.stringify({ message }),
    });
    json = await res.json();
  } while (["QUOTA_EXCEEDED", "UNAVAILABLE"].includes(fcmCode(json)) && attempts < 3);
  const code = res.ok ? null : fcmCode(json);
  if (code === "UNREGISTERED") db.prepare("DELETE FROM devices WHERE token = ?").run(target.token);
  db.prepare("INSERT INTO deliveries (booking, target, status, attempts, name, error) VALUES (?, ?, ?, ?, ?, ?)")
    .run(booking.id, target.token ?? `/topics/${target.topic}`, res.status, attempts, json.name ?? null, code);
  return { target: target.token ?? target.topic, status: res.status, error: code };
}

createServer(async (req, res) => {
  const chunks = [];
  for await (const c of req) chunks.push(c);
  const json = (status, v) => res.writeHead(status, { "Content-Type": "application/json" }).end(JSON.stringify(v));
  try {
    if (req.url === "/health") return res.end("ok");
    if (req.method === "POST" && req.url === "/devices") {
      const { device, token: tok } = JSON.parse(Buffer.concat(chunks).toString());
      db.prepare("INSERT INTO devices (device, token) VALUES (?, ?)").run(device, tok);
      await joinTopic(tok);
      return json(201, { device });
    }
    if (req.method === "POST" && req.url === "/announce") {
      const booking = JSON.parse(Buffer.concat(chunks).toString());
      const out = [];
      for (const d of db.prepare("SELECT * FROM devices ORDER BY id").all()) out.push(await send({ token: d.token }, booking));
      out.push(await send({ topic: "bookings" }, booking));
      return json(200, out);
    }
    res.writeHead(404).end();
  } catch (err) {
    res.writeHead(500, { "Content-Type": "text/plain" }).end(String(err.stack));
  }
}).listen(Number(process.env.PORT));
