// A marketplace in the shape of Cal.com's paid bookings: sellers onboard as Express accounts through
// Stripe's hosted onboarding, buyers pay through Checkout with a destination charge and the
// platform's fee, and the platform keeps its sellers in step from Connect webhooks.
import { createServer } from "node:http";
import { openDb, stripe } from "./common.mjs";

const db = openDb();
const BASE = process.env.BASE_URL;
const FEE_PERCENT = 10;
const setting = (key) => db.prepare("SELECT value FROM settings WHERE key = ?").get(key).value;

class HttpError extends Error {
  constructor(status, message) { super(message); this.status = status; }
}

async function addSeller({ name, email }) {
  const { lastInsertRowid: id } = db.prepare("INSERT INTO sellers (name, charges_enabled) VALUES (?, 0)").run(name);
  const account = await stripe.accounts.create({
    type: "express", country: "US", email, business_profile: { name },
    capabilities: { card_payments: { requested: true }, transfers: { requested: true } },
    metadata: { seller: String(id) },
  });
  db.prepare("UPDATE sellers SET account_id = ? WHERE id = ?").run(account.id, id);
  const link = await stripe.accountLinks.create({
    account: account.id, type: "account_onboarding",
    refresh_url: `${BASE}/sellers/${id}/reauth`, return_url: `${BASE}/sellers/${id}/return`,
  });
  return { id: Number(id), account: account.id, onboard: link.url };
}

function seller(id) {
  const s = db.prepare("SELECT * FROM sellers WHERE id = ?").get(Number(id));
  if (!s) throw new HttpError(404, "no such seller");
  return s;
}

async function returned(id) {
  const s = seller(id);
  const account = await stripe.accounts.retrieve(s.account_id);
  db.prepare("UPDATE sellers SET charges_enabled = ? WHERE id = ?").run(account.charges_enabled ? 1 : 0, s.id);
  return { id: s.id, charges_enabled: account.charges_enabled, due: account.requirements.currently_due };
}

async function order({ seller: sellerId, item, amount }) {
  const s = seller(sellerId);
  if (!s.charges_enabled) throw new HttpError(409, "seller can't take payments yet");
  const fee = Math.round((amount * FEE_PERCENT) / 100);
  const { lastInsertRowid: id } = db.prepare("INSERT INTO orders (seller_id, item, amount, fee, status) VALUES (?, ?, ?, ?, 'open')")
    .run(s.id, item, amount, fee);
  const session = await stripe.checkout.sessions.create({
    mode: "payment",
    line_items: [{ quantity: 1, price_data: { currency: "usd", unit_amount: amount, product_data: { name: item } } }],
    payment_intent_data: { application_fee_amount: fee, transfer_data: { destination: s.account_id } },
    success_url: `${BASE}/orders/${id}/paid?session_id={CHECKOUT_SESSION_ID}`,
    metadata: { order: String(id) },
  });
  db.prepare("UPDATE orders SET session_id = ? WHERE id = ?").run(session.id, id);
  return { id: Number(id), fee, pay: session.url };
}

async function paid(id, sessionId) {
  const session = await stripe.checkout.sessions.retrieve(sessionId, { expand: ["payment_intent.latest_charge"] });
  const charge = session.payment_intent.latest_charge;
  db.prepare("UPDATE orders SET status = ?, transfer_id = ? WHERE id = ?").run(session.payment_status, charge.transfer, Number(id));
  return { id: Number(id), status: session.payment_status, fee: charge.application_fee_amount, transfer: charge.transfer };
}

// earnings is what a seller sees: their balance, read as their own account with stripeAccount.
async function earnings(id) {
  const s = seller(id);
  const balance = await stripe.balance.retrieve({}, { stripeAccount: s.account_id });
  return { id: s.id, available: balance.available };
}

function webhook(endpoint, raw, signature) {
  let event;
  try {
    event = stripe.webhooks.constructEvent(raw, signature, setting(`${endpoint}_secret`));
  } catch (err) {
    throw new HttpError(400, `webhook signature: ${err.message}`);
  }
  const obj = event.data.object;
  db.prepare("INSERT INTO events (endpoint, type, account, object_id) VALUES (?, ?, ?, ?)").run(endpoint, event.type, event.account ?? null, obj.id);
  if (event.type === "account.updated") {
    db.prepare("UPDATE sellers SET charges_enabled = ? WHERE account_id = ?").run(obj.charges_enabled ? 1 : 0, obj.id);
  }
  return { received: true };
}

function body(req) {
  return new Promise((resolve, reject) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", () => resolve(Buffer.concat(chunks).toString()));
    req.on("error", reject);
  });
}

createServer(async (req, res) => {
  const url = new URL(req.url, "http://app");
  const send = (status, value) => {
    res.writeHead(status, { "Content-Type": "application/json" });
    res.end(JSON.stringify(value));
  };
  try {
    const raw = await body(req);
    let m;
    if (req.method === "GET" && url.pathname === "/health") return send(200, { ok: true });
    if (req.method === "POST" && url.pathname === "/sellers") return send(201, await addSeller(JSON.parse(raw)));
    if (req.method === "GET" && (m = url.pathname.match(/^\/sellers\/(\d+)\/return$/))) return send(200, await returned(m[1]));
    if (req.method === "GET" && (m = url.pathname.match(/^\/sellers\/(\d+)\/earnings$/))) return send(200, await earnings(m[1]));
    if (req.method === "POST" && url.pathname === "/orders") return send(201, await order(JSON.parse(raw)));
    if (req.method === "GET" && (m = url.pathname.match(/^\/orders\/(\d+)\/paid$/))) return send(200, await paid(m[1], url.searchParams.get("session_id")));
    if (req.method === "POST" && (m = url.pathname.match(/^\/webhooks\/(stripe|connect)$/))) {
      const endpoint = m[1] === "stripe" ? "platform" : "connect";
      return send(200, webhook(endpoint, raw, String(req.headers["stripe-signature"] ?? "")));
    }
    send(404, { error: "not found" });
  } catch (err) {
    send(err.status ?? 500, { error: err.message });
  }
}).listen(Number(process.env.PORT));
