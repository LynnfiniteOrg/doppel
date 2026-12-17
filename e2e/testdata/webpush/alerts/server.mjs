// A small app that keeps its users' push subscriptions and announces bookings to them, speaking
// Web Push itself with Node's crypto and fetch: RFC 8291 (aes128gcm) encryption and RFC 8292
// VAPID, as the web-push library does. It deletes a subscription the push service says is gone and
// retries after a 429.
import { createServer } from "node:http";
import crypto from "node:crypto";
import { DatabaseSync } from "node:sqlite";

const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec(`
  CREATE TABLE IF NOT EXISTS subscriptions (id INTEGER PRIMARY KEY, device TEXT NOT NULL, endpoint TEXT NOT NULL UNIQUE, p256dh TEXT NOT NULL, auth TEXT NOT NULL);
  CREATE TABLE IF NOT EXISTS deliveries (id INTEGER PRIMARY KEY, booking INTEGER, device TEXT, status INTEGER, attempts INTEGER, location TEXT);
`);

const b64 = (buf) => Buffer.from(buf).toString("base64url");
const unb64 = (s) => Buffer.from(s, "base64url");
const hkdf = (salt, ikm, info, len) => Buffer.from(crypto.hkdfSync("sha256", ikm, salt, info, len));

// RFC 8291: a fresh ECDH key and salt for every message, in one record.
function encrypt(sub, plaintext) {
  const ua = unb64(sub.p256dh), auth = unb64(sub.auth);
  const ecdh = crypto.createECDH("prime256v1");
  const as = ecdh.generateKeys();
  const secret = ecdh.computeSecret(ua);
  const salt = crypto.randomBytes(16);
  const ikm = hkdf(auth, secret, Buffer.concat([Buffer.from("WebPush: info\0"), ua, as]), 32);
  const cek = hkdf(salt, ikm, Buffer.from("Content-Encoding: aes128gcm\0"), 16);
  const nonce = hkdf(salt, ikm, Buffer.from("Content-Encoding: nonce\0"), 12);
  const cipher = crypto.createCipheriv("aes-128-gcm", cek, nonce);
  const sealed = Buffer.concat([cipher.update(Buffer.concat([Buffer.from(plaintext), Buffer.from([2])])), cipher.final(), cipher.getAuthTag()]);
  const header = Buffer.alloc(21);
  salt.copy(header, 0);
  header.writeUInt32BE(4096, 16);
  header[20] = as.length;
  return Buffer.concat([header, as, sealed]);
}

// RFC 8292: an ES256 JWT for the push service's origin, valid for 12 hours.
function vapid(endpoint) {
  const pub = unb64(process.env.VAPID_PUBLIC_KEY);
  const key = crypto.createPrivateKey({ format: "jwk", key: {
    kty: "EC", crv: "P-256", d: process.env.VAPID_PRIVATE_KEY, x: b64(pub.subarray(1, 33)), y: b64(pub.subarray(33)),
  } });
  const claims = { aud: new URL(endpoint).origin, exp: Math.floor(Date.now() / 1000) + 12 * 3600, sub: process.env.VAPID_SUBJECT };
  const input = b64(JSON.stringify({ typ: "JWT", alg: "ES256" })) + "." + b64(JSON.stringify(claims));
  const sig = crypto.sign("sha256", Buffer.from(input), { key, dsaEncoding: "ieee-p1363" });
  return `vapid t=${input}.${b64(sig)}, k=${process.env.VAPID_PUBLIC_KEY}`;
}

async function push(sub, booking) {
  const payload = JSON.stringify({ title: "Booking confirmed", body: `${booking.room} at ${booking.at}`, url: `/bookings/${booking.id}` });
  let res, attempts = 0;
  do {
    attempts++;
    res = await fetch(sub.endpoint, {
      method: "POST",
      headers: {
        "Content-Encoding": "aes128gcm", "Content-Type": "application/octet-stream",
        TTL: "3600", Urgency: "high", Topic: `booking-${booking.id}`, Authorization: vapid(sub.endpoint),
      },
      body: encrypt(sub, payload),
    });
    await res.text();
  } while (res.status === 429 && attempts < 3);
  if (res.status === 404 || res.status === 410) db.prepare("DELETE FROM subscriptions WHERE id = ?").run(sub.id);
  db.prepare("INSERT INTO deliveries (booking, device, status, attempts, location) VALUES (?, ?, ?, ?, ?)")
    .run(booking.id, sub.device, res.status, attempts, res.headers.get("location"));
  return { device: sub.device, status: res.status };
}

createServer(async (req, res) => {
  const chunks = [];
  for await (const c of req) chunks.push(c);
  const json = (status, v) => res.writeHead(status, { "Content-Type": "application/json" }).end(JSON.stringify(v));
  try {
    if (req.url === "/health") return res.end("ok");
    if (req.method === "GET" && req.url === "/subscriptions") {
      return json(200, db.prepare("SELECT device, endpoint FROM subscriptions ORDER BY id").all());
    }
    if (req.method === "POST" && req.url === "/subscriptions") {
      const { device, subscription } = JSON.parse(Buffer.concat(chunks).toString());
      db.prepare("INSERT INTO subscriptions (device, endpoint, p256dh, auth) VALUES (?, ?, ?, ?)")
        .run(device, subscription.endpoint, subscription.keys.p256dh, subscription.keys.auth);
      return json(201, { device });
    }
    if (req.method === "POST" && req.url === "/announce") {
      const booking = JSON.parse(Buffer.concat(chunks).toString());
      const out = [];
      for (const sub of db.prepare("SELECT * FROM subscriptions ORDER BY id").all()) out.push(await push(sub, booking));
      return json(200, out);
    }
    res.writeHead(404).end();
  } catch (err) {
    res.writeHead(500, { "Content-Type": "text/plain" }).end(String(err.stack));
  }
}).listen(Number(process.env.PORT));
