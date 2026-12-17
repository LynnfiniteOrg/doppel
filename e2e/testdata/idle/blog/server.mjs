// A blog that does what Ghost does when a post is published: it answers first, then, in the
// background, builds the webhook's payload (CPU work that takes PUBLISH_WORK_MS, longer than any
// fixed quiet period), sends it to the subscriber the site is configured with, and, RECORD_DELAY_MS
// later, records in its database how the delivery went. A reader who asks for the post next sees
// that record. Both delays are the app's own, so whether a read right after the publish sees the
// record doesn't depend on how busy the machine is.
import { createServer } from "node:http";
import { DatabaseSync } from "node:sqlite";

const db = new DatabaseSync(process.env.DATABASE_PATH);
const work = Number(process.env.PUBLISH_WORK_MS ?? 150);
const recordDelay = Number(process.env.RECORD_DELAY_MS ?? 100);

// Housekeeping that repeats for as long as the app runs, as a database pool's or a metrics flush
// does. It never makes the app busy.
setInterval(() => {}, 25);

async function announce(post) {
  const end = performance.now() + work;
  while (performance.now() < end) {} // serializing the post
  const res = await fetch(process.env.WEBHOOK_BASE + "/blog/published", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ event: "post.published", post }),
  });
  await res.text();
  await new Promise((r) => setTimeout(r, recordDelay)); // writing the outcome waits its turn
  db.prepare("UPDATE posts SET delivered_status = ?, delivered_at = ? WHERE id = ?").run(res.status, new Date().toISOString(), post.id);
}

createServer(async (req, res) => {
  const chunks = [];
  for await (const c of req) chunks.push(c);
  const json = (status, body) => {
    res.writeHead(status, { "Content-Type": "application/json" });
    res.end(JSON.stringify(body));
  };
  if (req.url === "/health") return res.end("ok");
  if (req.method === "POST" && req.url === "/posts") {
    const { title } = JSON.parse(Buffer.concat(chunks).toString());
    const { lastInsertRowid } = db.prepare("INSERT INTO posts (title) VALUES (?)").run(title);
    const post = { id: Number(lastInsertRowid), title };
    json(201, post);
    setImmediate(() => announce(post).catch((err) => console.error("announce:", err)));
    return;
  }
  if (req.method === "POST" && req.url === "/inbound") {
    // An email reaches the blog through Mailgun: it answers with whether the latest post's webhook
    // has been recorded by now.
    const latest = db.prepare("SELECT delivered_status FROM posts ORDER BY id DESC LIMIT 1").get();
    return json(200, { saw: latest?.delivered_status ?? null });
  }
  const m = req.method === "GET" && req.url.match(/^\/posts\/(\d+)$/);
  if (m) return json(200, db.prepare("SELECT * FROM posts WHERE id = ?").get(Number(m[1])) ?? null);
  json(404, { error: "not found" });
}).listen(Number(process.env.PORT));
