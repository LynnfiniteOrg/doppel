// Passwordless login with Twilio Verify: a code by text message (or email), checked, cancelable.
import { createServer } from "node:http";
import { openDb, twilioClient } from "./common.mjs";

const db = openDb();
const verify = twilioClient().verify.v2.services(
  db.prepare("SELECT value FROM settings WHERE key = 'verify_service'").get().value);

class HttpError extends Error {
  constructor(status, message) { super(message); this.status = status; }
}

// Twilio's errors arrive as RestException, with Twilio's status and code.
function twilioError(err) {
  if (err.code === 20404) return new HttpError(410, "no pending verification");
  if (err.code === 60202) return new HttpError(429, "too many attempts");
  return new HttpError(502, `twilio ${err.status} ${err.code}: ${err.message}`);
}

async function start({ contact, channel }) {
  const v = await verify.verifications.create({ to: contact, channel: channel ?? "sms", locale: "en" }).catch((e) => { throw twilioError(e); });
  db.prepare("INSERT INTO logins (contact, verification_sid, status) VALUES (?, ?, ?)").run(contact, v.sid, v.status);
  return { sid: v.sid, status: v.status, attempts: v.sendCodeAttempts.length };
}

async function check({ contact, code }) {
  const c = await verify.verificationChecks.create({ to: contact, code }).catch((e) => { throw twilioError(e); });
  db.prepare("UPDATE logins SET status = ? WHERE verification_sid = ?").run(c.status, c.sid);
  if (c.status !== "approved") throw new HttpError(401, "wrong code");
  return { status: c.status };
}

async function cancel({ sid }) {
  const v = await verify.verifications(sid).update({ status: "canceled" }).catch((e) => { throw twilioError(e); });
  db.prepare("UPDATE logins SET status = ? WHERE verification_sid = ?").run(v.status, v.sid);
  return { status: v.status };
}

async function route(req, raw) {
  const url = new URL(req.url, "http://app");
  const body = () => JSON.parse(raw || "{}");
  if (req.method === "GET" && url.pathname === "/health") return { ok: true };
  if (req.method === "POST" && url.pathname === "/login/start") return start(body());
  if (req.method === "POST" && url.pathname === "/login/check") return check(body());
  if (req.method === "POST" && url.pathname === "/login/cancel") return cancel(body());
  if (req.method === "GET" && url.pathname.startsWith("/login/")) {
    const v = await verify.verifications(url.pathname.slice(7)).fetch().catch((e) => { throw twilioError(e); });
    return { status: v.status, channel: v.channel, to: v.to };
  }
  throw new HttpError(404, "not found");
}

createServer((req, res) => {
  let raw = "";
  req.on("data", (c) => (raw += c));
  req.on("end", async () => {
    let status = 200, payload;
    try {
      payload = await route(req, raw);
    } catch (err) {
      status = err.status && err.status < 600 && err instanceof HttpError ? err.status : 500;
      payload = { error: err.message };
    }
    res.writeHead(status, { "Content-Type": "application/json" });
    res.end(JSON.stringify(payload));
  });
}).listen(Number(process.env.PORT));
