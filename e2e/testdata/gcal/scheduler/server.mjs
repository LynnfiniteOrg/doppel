// A small scheduling app on Google Calendar, speaking its API with Node's fetch as googleapis does,
// by Google's real hosts: a service account's JWT exchanged at oauth2.googleapis.com, then
// www.googleapis.com/calendar/v3. A booking is checked against freeBusy and written as an event
// with the guest and a Meet link. The app watches its calendar and, on each push notification it
// verifies (the channel's id and token), syncs the changes with its sync token.
import { createServer } from "node:http";
import crypto from "node:crypto";
import { DatabaseSync } from "node:sqlite";

const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec(`
  CREATE TABLE IF NOT EXISTS bookings (id INTEGER PRIMARY KEY, guest TEXT NOT NULL, start TEXT NOT NULL, event TEXT, meet TEXT);
  CREATE TABLE IF NOT EXISTS notifications (id INTEGER PRIMARY KEY, state TEXT, number TEXT, verified TEXT, changed TEXT);
  CREATE TABLE IF NOT EXISTS kv (k TEXT PRIMARY KEY, v TEXT);
`);
const get = (k) => db.prepare("SELECT v FROM kv WHERE k = ?").get(k)?.v;
const put = (k, v) => db.prepare("INSERT INTO kv (k, v) VALUES (?, ?) ON CONFLICT (k) DO UPDATE SET v = excluded.v").run(k, v);

const sa = JSON.parse(process.env.GOOGLE_SERVICE_ACCOUNT);
const API = "https://www.googleapis.com/calendar/v3";
const PUBLIC = "https://scheduler.example.com";
const SLOT_MINUTES = 30;
const b64 = (v) => Buffer.from(typeof v === "string" ? v : JSON.stringify(v)).toString("base64url");

let accessToken;
async function token() {
  if (accessToken) return accessToken;
  const now = Math.floor(Date.now() / 1000);
  const input = b64({ alg: "RS256", typ: "JWT", kid: sa.private_key_id }) + "." +
    b64({ iss: sa.client_email, scope: "https://www.googleapis.com/auth/calendar", aud: "https://oauth2.googleapis.com/token", iat: now, exp: now + 3600 });
  const assertion = input + "." + crypto.sign("sha256", Buffer.from(input), sa.private_key).toString("base64url");
  const res = await fetch("https://oauth2.googleapis.com/token", {
    method: "POST", headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({ grant_type: "urn:ietf:params:oauth:grant-type:jwt-bearer", assertion }),
  });
  const json = await res.json();
  if (!res.ok) throw new Error(`token: ${res.status} ${JSON.stringify(json)}`);
  return (accessToken = json.access_token);
}

async function api(method, path, body) {
  const res = await fetch(API + path, {
    method, headers: { Authorization: `Bearer ${await token()}`, "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await res.text();
  return { status: res.status, json: text ? JSON.parse(text) : {} };
}

async function setup() {
  const watch = await api("POST", "/calendars/primary/events/watch", { id: "scheduler-1", type: "web_hook", address: `${PUBLIC}/hooks/gcal`, token: "watch-secret" });
  if (watch.status !== 200) throw new Error(`watch: ${watch.status} ${JSON.stringify(watch.json)}`);
  put("channel", watch.json.id);
  put("resource", watch.json.resourceId);
  const hours = await api("POST", "/calendars/primary/events", {
    summary: "Office hours", start: { dateTime: "2026-01-05T10:00:00", timeZone: "Europe/London" },
    end: { dateTime: "2026-01-05T11:00:00", timeZone: "Europe/London" }, recurrence: ["RRULE:FREQ=WEEKLY;BYDAY=MO,WE;COUNT=6"],
  });
  if (hours.status !== 200) throw new Error(`office hours: ${hours.status} ${JSON.stringify(hours.json)}`);
  const list = await api("GET", "/calendars/primary/events");
  put("sync", list.json.nextSyncToken);
  return [200, { channel: watch.json.id }];
}

async function book({ guest, start }) {
  const end = new Date(Date.parse(start) + SLOT_MINUTES * 60000).toISOString().replace(".000Z", "Z");
  const fb = await api("POST", "/freeBusy", { timeMin: start, timeMax: end, items: [{ id: "primary" }] });
  if (fb.json.calendars.primary.busy.length > 0) return [409, { error: "that time is taken", busy: fb.json.calendars.primary.busy }];
  const ev = await api("POST", "/calendars/primary/events?conferenceDataVersion=1&sendUpdates=all", {
    summary: `Booking: ${guest}`, start: { dateTime: start }, end: { dateTime: end }, attendees: [{ email: `${guest.toLowerCase()}@example.com` }],
    conferenceData: { createRequest: { requestId: `booking-${guest}`, conferenceSolutionKey: { type: "hangoutsMeet" } } },
    reminders: { useDefault: false, overrides: [{ method: "email", minutes: 60 }] },
  });
  if (ev.status !== 200) throw new Error(`insert: ${ev.status} ${JSON.stringify(ev.json)}`);
  const { lastInsertRowid: id } = db.prepare("INSERT INTO bookings (guest, start, event, meet) VALUES (?, ?, ?, ?)").run(guest, start, ev.json.id, ev.json.hangoutLink);
  return [201, { id: Number(id), meet: ev.json.hangoutLink }];
}

async function notified(req) {
  const verified = req.headers["x-goog-channel-id"] === get("channel") && req.headers["x-goog-channel-token"] === "watch-secret" &&
    req.headers["x-goog-resource-id"] === get("resource") ? "yes" : "no";
  let changed = "";
  if (verified === "yes" && req.headers["x-goog-resource-state"] === "exists" && get("sync")) {
    const res = await api("GET", "/calendars/primary/events?syncToken=" + encodeURIComponent(get("sync")));
    if (res.status === 200) {
      changed = res.json.items.map((e) => e.summary + ":" + e.status).join(", ");
      put("sync", res.json.nextSyncToken);
    } else {
      changed = "sync failed " + res.status;
    }
  }
  db.prepare("INSERT INTO notifications (state, number, verified, changed) VALUES (?, ?, ?, ?)").run(
    req.headers["x-goog-resource-state"], req.headers["x-goog-message-number"], verified, changed);
  return [verified === "yes" ? 200 : 401, {}];
}

createServer(async (req, res) => {
  const chunks = [];
  for await (const c of req) chunks.push(c);
  const body = Buffer.concat(chunks).toString();
  let status = 404, out = { error: "not found" };
  try {
    if (req.url === "/health") [status, out] = [200, { ok: true }];
    else if (req.method === "POST" && req.url === "/setup") [status, out] = await setup();
    else if (req.method === "POST" && req.url === "/bookings") [status, out] = await book(JSON.parse(body));
    else if (req.method === "POST" && req.url === "/hooks/gcal") [status, out] = await notified(req);
  } catch (e) {
    [status, out] = [500, { error: String(e.message) }];
  }
  res.writeHead(status, { "Content-Type": "application/json" });
  res.end(JSON.stringify(out));
}).listen(process.env.PORT);
