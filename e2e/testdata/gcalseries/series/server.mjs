// Daily office hours in Google Calendar, from Monday 5 January. The seed cancels Friday's. What the app does with
// the others on a holiday is the line the test changes.
import { createServer } from "node:http";
import crypto from "node:crypto";
import { DatabaseSync } from "node:sqlite";

const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec("CREATE TABLE IF NOT EXISTS kv (k TEXT PRIMARY KEY, v TEXT)");

const sa = JSON.parse(process.env.GOOGLE_SERVICE_ACCOUNT);
const b64 = (v) => Buffer.from(typeof v === "string" ? v : JSON.stringify(v)).toString("base64url");
let access;
async function token() {
  if (access) return access;
  const now = Math.floor(Date.now() / 1000);
  const input = b64({ alg: "RS256", typ: "JWT", kid: sa.private_key_id }) + "." +
    b64({ iss: sa.client_email, scope: "https://www.googleapis.com/auth/calendar", aud: "https://oauth2.googleapis.com/token", iat: now, exp: now + 3600 });
  const assertion = input + "." + crypto.sign("sha256", Buffer.from(input), sa.private_key).toString("base64url");
  const res = await fetch("https://oauth2.googleapis.com/token", {
    method: "POST", headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({ grant_type: "urn:ietf:params:oauth:grant-type:jwt-bearer", assertion }),
  });
  if (!res.ok) throw new Error(`token: ${res.status}`);
  return (access = (await res.json()).access_token);
}

async function api(method, path, body) {
  const res = await fetch("https://www.googleapis.com/calendar/v3/calendars/primary/events" + path, {
    method, headers: { Authorization: `Bearer ${await token()}`, "Content-Type": "application/json" },
    body: body && JSON.stringify(body),
  });
  const text = await res.text();
  if (!res.ok) throw new Error(`${method} ${path}: ${res.status} ${text}`);
  return text ? JSON.parse(text) : {};
}

const at = (time) => ({ dateTime: time, timeZone: "Europe/London" });
const hours = (summary) => ({ summary, start: at("2026-01-05T10:00:00"), end: at("2026-01-05T11:00:00"), recurrence: ["RRULE:FREQ=DAILY;COUNT=20"] });
const meeting = (series, day) => `/${series}_202601${day}T100000Z`;

async function holiday(series) {
  await api("GET", "/" + series);
  // holiday
}

createServer(async (req, res) => {
  let status = 200, out = { ok: true };
  try {
    if (req.url === "/setup") {
      const { id } = await api("POST", "", hours("Office hours"));
      await api("DELETE", meeting(id, "09"));
      db.prepare("INSERT INTO kv VALUES ('series', ?)").run(id);
    } else if (req.url === "/holiday") {
      await holiday(db.prepare("SELECT v FROM kv WHERE k = 'series'").get().v);
    }
  } catch (e) {
    [status, out] = [500, { error: String(e.message) }];
  }
  res.writeHead(status, { "Content-Type": "application/json" });
  res.end(JSON.stringify(out));
}).listen(process.env.PORT);
