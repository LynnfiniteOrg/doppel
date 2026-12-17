// A support desk: a ticket sends its requester an email whose Reply-To carries the ticket's token;
// a reply arrives from the mail provider at /inbound/<provider>, is authenticated, threaded onto
// the ticket by In-Reply-To, checked against the token in its recipient, and stored.
import { createServer } from "node:http";
import { openDb } from "./common.mjs";
import { providers } from "./providers.mjs";

const db = openDb();
const name = process.env.MAIL_PROVIDER;
const mail = providers[name];
if (!mail) throw new Error(`unknown MAIL_PROVIDER ${name}`);

async function ticket(body) {
  const { lastInsertRowid } = db.prepare("INSERT INTO tickets (email, subject, token, message_id) VALUES (?, ?, '', '')").run(body.email, body.subject);
  const id = Number(lastInsertRowid);
  const t = { id, email: body.email, subject: body.subject, token: `Tk${id}Zq` };
  const messageId = await mail.send(t);
  db.prepare("UPDATE tickets SET token = ?, message_id = ? WHERE id = ?").run(t.token, messageId, id);
  return { status: 200, body: { id, message_id: messageId } };
}

async function inbound(req, raw) {
  const msg = await mail.receive(req.headers, raw);
  if (!msg) return { status: 401, body: { error: "bad signature" } };
  const t = db.prepare("SELECT * FROM tickets WHERE message_id = ?").get(msg.inReplyTo);
  if (!t) return { status: 404, body: { error: `no ticket for In-Reply-To ${msg.inReplyTo}` } };
  const token = /^reply\+([^@]+)@/.exec(msg.recipient)?.[1];
  if (token !== t.token) return { status: 403, body: { error: `token ${token} is not ticket ${t.id}'s` } };
  const body = msg.text.trim();
  const { lastInsertRowid } = db.prepare("INSERT INTO replies (ticket_id, sender, subject, body, in_reply_to, host) VALUES (?, ?, ?, ?, ?, ?)")
    .run(t.id, msg.from, msg.subject, body, msg.inReplyTo, req.headers.host);
  return { status: 200, body: { reply: Number(lastInsertRowid), ticket: t.id, body } };
}

function show(id) {
  const t = db.prepare("SELECT * FROM tickets WHERE id = ?").get(id);
  if (!t) return { status: 404, body: { error: "no such ticket" } };
  return { status: 200, body: { ...t, replies: db.prepare("SELECT sender, subject, body FROM replies WHERE ticket_id = ? ORDER BY id").all(id) } };
}

createServer(async (req, res) => {
  if (req.url === "/health") return res.end("ok");
  const chunks = [];
  for await (const chunk of req) chunks.push(chunk);
  const raw = Buffer.concat(chunks);
  let out;
  try {
    if (req.method === "POST" && req.url === "/tickets") out = await ticket(JSON.parse(raw));
    else if (req.method === "POST" && req.url === `/inbound/${name}`) out = await inbound(req, raw);
    else if (req.method === "GET" && /^\/tickets\/\d+$/.test(req.url)) out = show(Number(req.url.split("/")[2]));
    else out = { status: 404, body: { error: "not found" } };
  } catch (e) {
    out = { status: 500, body: { error: e.message } };
  }
  res.writeHead(out.status, { "Content-Type": "application/json" }).end(JSON.stringify(out.body));
}).listen(Number(process.env.PORT), "127.0.0.1");
