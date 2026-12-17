// A small app that mails its users: a welcome email with an attachment at signup, a newsletter to
// everyone, and delivery events read back where the provider has them.
import { createServer } from "node:http";
import { openDb } from "./common.mjs";
import { providers, useBase } from "./providers.mjs";

const db = openDb();
const stored = db.prepare("SELECT value FROM settings WHERE key = 'mail_api_url'").get();
if (stored) useBase(stored.value);
const mail = providers[process.env.MAIL_PROVIDER];
if (!mail) throw new Error(`unknown MAIL_PROVIDER ${process.env.MAIL_PROVIDER}`);
const FROM = "Booking <hello@mg.example.com>";

async function signup(body) {
  const { lastInsertRowid: id } = db.prepare("INSERT INTO users (email, name) VALUES (?, ?)").run(body.email, body.name);
  const providerId = await mail.send({
    from: FROM, to: [body.email], subject: `Welcome, ${body.name}`,
    text: `Hello ${body.name}, thanks for signing up.`, html: `<p>Hello ${body.name}, thanks for signing up.</p>`,
    tag: "welcome", vars: { user_id: Number(id) },
    attachment: { filename: "terms.txt", type: "text/plain", content: "Be kind." },
  });
  db.prepare("INSERT INTO sent (kind, provider_id) VALUES ('welcome', ?)").run(providerId);
  return { id: Number(id), provider_id: providerId };
}

async function newsletter() {
  const users = db.prepare("SELECT * FROM users ORDER BY id").all();
  const ids = await mail.batch({
    from: FROM, subject: "News for {{name}}", html: "<p>Dear {{name}}, here is the news.</p>",
    to: users.map((u) => ({ email: u.email, name: u.name, unsubscribe: `https://example.com/unsubscribe/${u.id}` })),
  });
  for (const id of ids) db.prepare("INSERT INTO sent (kind, provider_id) VALUES ('newsletter', ?)").run(id);
  return { sent: users.length, provider_ids: ids };
}

async function deliveries() {
  if (!mail.deliveries) return { deliveries: null };
  const { list, next } = await mail.deliveries();
  db.prepare("INSERT INTO settings (key, value) VALUES ('events_next', ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value").run(next);
  for (const d of list) db.prepare("INSERT INTO deliveries (recipient, event, message_id) VALUES (?, ?, ?)").run(d.recipient, d.event, d.message_id);
  return { deliveries: list, next };
}

const routes = { "POST /signup": signup, "POST /newsletter": newsletter, "POST /deliveries": deliveries };

createServer(async (req, res) => {
  if (req.url === "/health") return res.end("ok");
  let raw = "";
  for await (const chunk of req) raw += chunk;
  const route = routes[`${req.method} ${req.url}`];
  try {
    if (!route) throw Object.assign(new Error("not found"), { status: 404 });
    const out = await route(raw ? JSON.parse(raw) : {});
    res.writeHead(200, { "Content-Type": "application/json" }).end(JSON.stringify(out));
  } catch (e) {
    res.writeHead(e.status ?? 500, { "Content-Type": "application/json" }).end(JSON.stringify({ error: e.message }));
  }
}).listen(Number(process.env.PORT), "127.0.0.1");
