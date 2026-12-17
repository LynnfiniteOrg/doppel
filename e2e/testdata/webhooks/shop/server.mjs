// A small shop that tells the webhook targets its users configured (stored in its database) about
// new orders, signing each delivery over a timestamp the way Stripe-style senders do, and retrying a
// delivery that fails.
import { createServer } from "node:http";
import { createHmac } from "node:crypto";
import { openDb } from "./common.mjs";

const db = openDb();
const secret = process.env.WEBHOOK_SECRET;

async function deliver(hook, order) {
  const event = { type: "order.created", order: { id: order.id, item: order.item, quantity: order.quantity } };
  const ts = Math.floor(Date.now() / 1000);
  let body, contentType;
  if (hook.encoding === "form") {
    body = new URLSearchParams({ event: event.type, order_id: String(order.id), item: order.item }).toString();
    contentType = "application/x-www-form-urlencoded";
  } else {
    body = JSON.stringify(event);
    contentType = "application/json";
  }
  const signature = createHmac("sha256", secret).update(`${ts}.${body}`).digest("hex");
  let res, attempts = 0;
  do {
    attempts++;
    res = await fetch(hook.url, {
      method: "POST",
      headers: {
        "Content-Type": contentType,
        "X-Shop-Event": event.type,
        "X-Shop-Signature": `t=${ts},v1=${signature}`,
        "Idempotency-Key": `order-${order.id}-hook-${hook.id}`,
      },
      body,
    });
    await res.text();
  } while (!res.ok && attempts < 3);
  db.prepare("INSERT INTO deliveries (hook, order_id, attempts, status) VALUES (?, ?, ?, ?)").run(hook.id, order.id, attempts, res.status);
}

createServer(async (req, res) => {
  const chunks = [];
  for await (const c of req) chunks.push(c);
  try {
    if (req.url === "/health") return res.end("ok");
    if (req.method === "POST" && req.url === "/hooks") {
      const { url, encoding } = JSON.parse(Buffer.concat(chunks).toString());
      const { lastInsertRowid } = db.prepare("INSERT INTO hooks (url, encoding) VALUES (?, ?)").run(url, encoding);
      res.writeHead(201, { "Content-Type": "application/json" });
      return res.end(JSON.stringify({ id: Number(lastInsertRowid), url }));
    }
    if (req.method === "POST" && req.url === "/orders") {
      const { item, quantity } = JSON.parse(Buffer.concat(chunks).toString());
      const { lastInsertRowid } = db.prepare("INSERT INTO orders (item, quantity) VALUES (?, ?)").run(item, quantity);
      const order = { id: Number(lastInsertRowid), item, quantity };
      const hooks = db.prepare("SELECT * FROM hooks ORDER BY id").all();
      for (const hook of hooks) await deliver(hook, order);
      res.writeHead(201, { "Content-Type": "application/json" });
      return res.end(JSON.stringify(order));
    }
    res.writeHead(404).end();
  } catch (err) {
    res.writeHead(500, { "Content-Type": "text/plain" }).end(String(err));
  }
}).listen(Number(process.env.PORT));
