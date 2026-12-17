// A per-seat SaaS selling through Paddle as merchant of record: a checkout transaction opened on
// the app's own page with Paddle.js, the subscription kept from webhooks, seats added with an
// immediate prorated charge, a partial refund, and a cancellation at the period's end.
import { createServer } from "node:http";
import { openDb, paddle, verify } from "./common.mjs";

const db = openDb();
const BASE = process.env.BASE_URL;
const setting = (key) => db.prepare("SELECT value FROM settings WHERE key = ?").get(key).value;
const REFUND = "300";

class HttpError extends Error {
  constructor(status, message) { super(message); this.status = status; }
}

function user(id) {
  const row = db.prepare("SELECT * FROM users WHERE id = ?").get(Number(id));
  if (!row) throw new HttpError(404, "no such user");
  return row;
}

async function checkout({ email, seats }) {
  const { lastInsertRowid: id } = db.prepare("INSERT INTO users (email, seats, status) VALUES (?, ?, 'checkout')").run(email, seats);
  const { data: txn } = await paddle("POST", "/transactions", {
    items: [{ price_id: setting("seat_price"), quantity: seats }, { price_id: setting("onboarding_price"), quantity: 1 }],
    custom_data: { user_id: String(id) },
    checkout: { url: `${BASE}/billing/pay` },
  });
  return { id: Number(id), transaction: txn.id, checkout: txn.checkout.url, total: txn.details.totals.grand_total };
}

async function addSeats(id, { seats }) {
  const u = user(id);
  const { data: sub } = await paddle("PATCH", `/subscriptions/${u.subscription_id}`, {
    items: [{ price_id: setting("seat_price"), quantity: seats }], proration_billing_mode: "prorated_immediately",
  });
  return { seats: sub.items[0].quantity };
}

async function refundOnboarding(id) {
  const u = user(id);
  const { data: txns } = await paddle("GET", `/transactions?customer_id=${u.customer_id}&origin=api&status=completed`);
  const line = txns[0].details.line_items.find((l) => l.price_id === setting("onboarding_price"));
  const { data: adj } = await paddle("POST", "/adjustments", {
    action: "refund", transaction_id: txns[0].id, reason: "Onboarding call skipped",
    items: [{ item_id: line.id, type: "partial", amount: REFUND }],
  });
  db.prepare("UPDATE users SET refunded = ? WHERE id = ?").run(adj.totals.total, u.id);
  return { refund: adj.id, total: adj.totals.total, status: adj.status };
}

async function cancel(id) {
  const u = user(id);
  const { data: sub } = await paddle("POST", `/subscriptions/${u.subscription_id}/cancel`, { effective_from: "next_billing_period" });
  return { scheduled: sub.scheduled_change.action, at: sub.scheduled_change.effective_at };
}

function webhook(req, raw, destination, secret) {
  if (!verify(raw, req.headers["paddle-signature"], secret)) throw new HttpError(400, "bad signature");
  const event = JSON.parse(raw);
  const d = event.data;
  db.prepare("INSERT INTO events (destination, type, entity_id) VALUES (?, ?, ?)").run(destination, event.event_type, d.id);
  if (destination !== "dashboard") return { ok: true };
  if (event.event_type === "transaction.completed") {
    const t = d.details.totals;
    db.prepare("INSERT INTO payments (transaction_id, user_id, origin, total, earnings) VALUES (?, ?, ?, ?, ?)")
      .run(d.id, d.custom_data?.user_id ?? null, d.origin, t.grand_total, t.earnings);
    if (d.custom_data?.user_id) {
      db.prepare("UPDATE users SET customer_id = ?, subscription_id = ? WHERE id = ?").run(d.customer_id, d.subscription_id, Number(d.custom_data.user_id));
    }
  } else if (event.event_type.startsWith("subscription.")) {
    // A subscription carries the custom data of the transaction that started it.
    db.prepare("UPDATE users SET subscription_id = ?, customer_id = ?, status = ?, seats = ?, scheduled = ? WHERE id = ?")
      .run(d.id, d.customer_id, d.status, d.items[0].quantity, d.scheduled_change?.action ?? null, Number(d.custom_data.user_id));
  } else if (event.event_type === "transaction.payment_failed") {
    db.prepare("UPDATE users SET status = 'payment_failed' WHERE id = ?").run(Number(d.custom_data.user_id));
  }
  return { ok: true };
}

async function route(req, raw) {
  const url = new URL(req.url ?? "/", "http://localhost");
  const m = req.method;
  if (m === "GET" && url.pathname === "/health") return { ok: true };
  if (m === "POST" && url.pathname === "/webhooks/paddle") return webhook(req, raw, "dashboard", process.env.PADDLE_WEBHOOK_SECRET);
  if (m === "POST" && url.pathname === "/webhooks/paddle-subscriptions") return webhook(req, raw, "subscriptions", setting("destination_secret"));
  if (m === "POST" && url.pathname === "/checkout") return checkout(JSON.parse(raw));
  const parts = url.pathname.split("/").filter(Boolean);
  if (parts[0] === "users" && parts.length === 2 && m === "GET") return user(parts[1]);
  if (parts[0] === "users" && parts.length === 3 && m === "POST") {
    if (parts[2] === "seats") return addSeats(parts[1], JSON.parse(raw));
    if (parts[2] === "refund") return refundOnboarding(parts[1]);
    if (parts[2] === "cancel") return cancel(parts[1]);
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
      status = err.status ?? 500;
      payload = { error: err.message };
    }
    res.writeHead(status, { "Content-Type": "application/json" });
    res.end(JSON.stringify(payload));
  });
}).listen(Number(process.env.PORT));
