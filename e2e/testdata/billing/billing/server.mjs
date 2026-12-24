// A small SaaS billing backend, in the shape of saas-starter's: plans from Stripe prices,
// subscribing through Checkout, the customer portal, and subscription webhooks.
import { createServer } from "node:http";
import { openDb, stripeClient } from "./common.mjs";

const db = openDb();
const stripe = stripeClient();
const BASE = process.env.BASE_URL;
const webhookSecret = process.env.STRIPE_WEBHOOK_SECRET;
// Each plan's Stripe price, by lookup key.
const PLANS = { base: "base_monthly", plus: "plus_monthly" };

class HttpError extends Error {
  constructor(status, message) { super(message); this.status = status; }
}

function user(id) {
  const row = db.prepare("SELECT * FROM users WHERE id = ?").get(Number(id));
  if (!row) throw new HttpError(404, "no such user");
  return row;
}

async function priceFor(plan) {
  const key = PLANS[plan];
  if (!key) throw new HttpError(400, "no such plan");
  const prices = await stripe.prices.list({ lookup_keys: [key], active: true });
  return prices.data[0];
}

async function pricing() {
  const prices = await stripe.prices.list({ active: true, type: "recurring", expand: ["data.product"] });
  return prices.data.map((p) => ({
    lookup_key: p.lookup_key, name: p.product.name, amount: p.unit_amount, trial_days: p.recurring.trial_period_days,
  }));
}

async function checkout(body) {
  const u = user(body.user_id);
  const price = await priceFor(body.plan);
  const session = await stripe.checkout.sessions.create({
    mode: "subscription",
    payment_method_types: ["card"],
    line_items: [{ price: price.id, quantity: 1 }],
    success_url: `${BASE}/checkout/success?session_id={CHECKOUT_SESSION_ID}`,
    cancel_url: `${BASE}/pricing`,
    client_reference_id: String(u.id),
    allow_promotion_codes: true,
    ...(u.customer_id ? { customer: u.customer_id } : { customer_email: u.email }),
  });
  return { url: session.url };
}

async function checkoutSuccess(sessionId) {
  const session = await stripe.checkout.sessions.retrieve(sessionId, { expand: ["customer", "subscription"] });
  const subscription = await stripe.subscriptions.retrieve(session.subscription.id, {
    expand: ["items.data.price.product", "default_payment_method"],
  });
  const price = subscription.items.data[0].price;
  db.prepare("UPDATE users SET customer_id = ?, subscription_id = ?, plan = ?, status = ? WHERE id = ?").run(
    session.customer.id, subscription.id, price.product.name, subscription.status, Number(session.client_reference_id));
  return { plan: price.product.name, status: subscription.status, card: subscription.default_payment_method.card.last4 };
}

async function changePlan(id, body) {
  const u = user(id);
  const price = await priceFor(body.plan);
  const current = await stripe.subscriptions.retrieve(u.subscription_id);
  const updated = await stripe.subscriptions.update(u.subscription_id, {
    items: [{ id: current.items.data[0].id, price: price.id }],
    proration_behavior: "create_prorations",
  });
  return { plan: updated.items.data[0].price.id === price.id ? body.plan : "unchanged" };
}

async function portal(id) {
  const u = user(id);
  const configurations = await stripe.billingPortal.configurations.list();
  let configuration = configurations.data[0];
  if (!configuration) {
    const prices = await stripe.prices.list({ active: true, type: "recurring" });
    configuration = await stripe.billingPortal.configurations.create({
      business_profile: { headline: "Manage your subscription" },
      features: {
        subscription_update: {
          enabled: true, default_allowed_updates: ["price"], proration_behavior: "create_prorations",
          products: prices.data.map((p) => ({ product: p.product, prices: [p.id] })),
        },
        subscription_cancel: { enabled: true, mode: "at_period_end" },
        payment_method_update: { enabled: true },
      },
    });
  }
  const session = await stripe.billingPortal.sessions.create({
    customer: u.customer_id, return_url: `${BASE}/users/${u.id}`, configuration: configuration.id,
  });
  return { url: session.url };
}

async function invoices(id) {
  const u = user(id);
  const out = [];
  // limit 1 makes the SDK page through with starting_after.
  for await (const invoice of stripe.invoices.list({ customer: u.customer_id, limit: 1 })) {
    out.push({ id: invoice.id, amount_paid: invoice.amount_paid, status: invoice.status });
  }
  return out;
}

function webhook(req, raw) {
  let event;
  try {
    event = stripe.webhooks.constructEvent(raw, String(req.headers["stripe-signature"] ?? ""), webhookSecret);
  } catch (err) {
    throw new HttpError(400, `webhook signature: ${err.message}`);
  }
  const obj = event.data.object;
  db.prepare("INSERT INTO events (type, object_id) VALUES (?, ?)").run(event.type, obj.id);
  if (event.type.startsWith("customer.subscription.")) {
    db.prepare(`INSERT INTO subscriptions (id, customer_id, status, price_id, cancel_at_period_end) VALUES (?, ?, ?, ?, ?)
      ON CONFLICT (id) DO UPDATE SET status = excluded.status, price_id = excluded.price_id,
      cancel_at_period_end = excluded.cancel_at_period_end`).run(
      obj.id, obj.customer, obj.status, obj.items.data[0].price.id, obj.cancel_at_period_end ? 1 : 0);
    db.prepare("UPDATE users SET status = ? WHERE subscription_id = ?").run(obj.status, obj.id);
  } else if (event.type === "invoice.paid") {
    db.prepare("INSERT INTO invoices (id, subscription_id, amount_paid) VALUES (?, ?, ?)").run(obj.id, obj.parent.subscription_details.subscription, obj.amount_paid);
  }
  return { received: true };
}

async function route(req, raw) {
  const url = new URL(req.url ?? "/", "http://localhost");
  const parts = url.pathname.split("/").filter(Boolean);
  const body = () => (raw ? JSON.parse(raw) : {});
  const m = req.method;
  if (m === "GET" && url.pathname === "/health") return { ok: true };
  if (m === "POST" && url.pathname === "/webhooks/stripe") return webhook(req, raw);
  if (m === "POST" && url.pathname === "/signup") {
    const info = db.prepare("INSERT INTO users (email) VALUES (?)").run(body().email);
    return { id: Number(info.lastInsertRowid) };
  }
  if (m === "GET" && url.pathname === "/pricing") return pricing();
  if (m === "POST" && url.pathname === "/checkout") return checkout(body());
  if (m === "GET" && url.pathname === "/checkout/success") return checkoutSuccess(url.searchParams.get("session_id"));
  if (parts[0] === "users" && parts.length === 2 && m === "GET") return user(parts[1]);
  if (parts[0] === "users" && parts.length === 3) {
    const [, id, action] = parts;
    if (m === "POST" && action === "plan") return changePlan(id, body());
    if (m === "POST" && action === "cancel") {
      const sub = await stripe.subscriptions.update(user(id).subscription_id, { cancel_at_period_end: true });
      return { cancel_at: sub.cancel_at };
    }
    if (m === "DELETE" && action === "subscription") {
      const sub = await stripe.subscriptions.cancel(user(id).subscription_id);
      return { status: sub.status };
    }
    if (m === "POST" && action === "portal") return portal(id);
    if (m === "GET" && action === "invoices") return invoices(id);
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
