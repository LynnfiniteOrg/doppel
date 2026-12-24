// A members backend in the shape of Ghost's: Checkout Sessions in Stripe's legacy subscription
// shape (no mode, the plan in subscription_data[items]), members linked from the
// checkout.session.completed webhook by reading the customer with its subscriptions expanded, and
// a card update through a setup-mode session.
import { createServer } from "node:http";
import { openDb, stripeClient } from "./common.mjs";

const db = openDb();
db.exec(`CREATE TABLE IF NOT EXISTS members (
  id INTEGER PRIMARY KEY, email TEXT NOT NULL, customer_id TEXT, subscription_id TEXT, price_id TEXT,
  status TEXT, trial_end INTEGER, card TEXT, attribution TEXT
)`);
const stripe = stripeClient({ apiVersion: "2020-08-27" });
const BASE = process.env.BASE_URL;
let webhookSecret = process.env.STRIPE_WEBHOOK_SECRET;
// Ghost in production mode registers its own webhook endpoint on every boot: created the first
// time, its id and secret kept, then updated with the current URL. REGISTER_WEBHOOK turns it on.
const GHOST_EVENTS = [
  "checkout.session.completed", "checkout.session.async_payment_succeeded", "checkout.session.async_payment_failed",
  "customer.subscription.deleted", "customer.subscription.updated", "customer.subscription.created",
  "invoice.payment_succeeded", "charge.refunded",
];
if (process.env.REGISTER_WEBHOOK) {
  db.exec("CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT)");
  const setting = (key) => db.prepare("SELECT value FROM settings WHERE key = ?").get(key)?.value;
  const url = `${BASE}/webhooks/stripe`;
  let id = setting("webhook_id");
  if (id) {
    const endpoint = await stripe.webhookEndpoints.update(id, { url, enabled_events: GHOST_EVENTS });
    if (endpoint.api_version !== "2020-08-27") throw new Error("Webhook has incorrect api_version");
    webhookSecret = setting("webhook_secret");
  } else {
    const endpoint = await stripe.webhookEndpoints.create({ url, enabled_events: GHOST_EVENTS, api_version: "2020-08-27" });
    db.prepare("INSERT INTO settings (key, value) VALUES ('webhook_id', ?), ('webhook_secret', ?)").run(endpoint.id, endpoint.secret);
    webhookSecret = endpoint.secret;
  }
}
const PLANS = { base: "base_monthly", plus: "plus_monthly" };
// The trial a member gets on top of the plan's own, in days.
const TRIAL_DAYS = 14;

class HttpError extends Error {
  constructor(status, message) { super(message); this.status = status; }
}

function member(id) {
  const row = db.prepare("SELECT * FROM members WHERE id = ?").get(Number(id));
  if (!row) throw new HttpError(404, "no such member");
  return row;
}

async function checkout(body) {
  const m = member(body.member_id);
  const [price] = (await stripe.prices.list({ lookup_keys: [PLANS[body.plan]], active: true })).data;
  const subscriptionData = {
    trial_from_plan: true,
    items: [{ plan: price.id }],
    metadata: { attribution_type: "url", attribution_url: "/pricing/", referrer_source: undefined },
  };
  if (body.trial) {
    delete subscriptionData.trial_from_plan;
    subscriptionData.trial_period_days = TRIAL_DAYS;
  }
  const session = await stripe.checkout.sessions.create({
    payment_method_types: ["card"],
    managed_payments: { enabled: false },
    success_url: `${BASE}/checkout/success?session_id={CHECKOUT_SESSION_ID}`,
    cancel_url: `${BASE}/pricing`,
    allow_promotion_codes: false,
    automatic_tax: { enabled: false },
    metadata: { name: m.email.split("@")[0], newsletters: "[]" },
    subscription_data: subscriptionData,
    ...(m.customer_id ? { customer: m.customer_id } : { customer_email: m.email }),
  });
  return { url: session.url };
}

async function updateCard(id) {
  const m = member(id);
  const session = await stripe.checkout.sessions.create({
    mode: "setup",
    managed_payments: { enabled: false },
    payment_method_types: ["card"],
    success_url: `${BASE}/members/${m.id}?card=updated`,
    cancel_url: `${BASE}/members/${m.id}`,
    customer_email: m.email,
    setup_intent_data: { metadata: { customer_id: m.customer_id } },
  });
  return { url: session.url };
}

// linkCustomer is Ghost's handler for a completed subscription checkout.
async function linkCustomer(session) {
  const customer = await stripe.customers.retrieve(session.customer, {
    expand: ["subscriptions.data.default_payment_method", "subscriptions"],
  });
  for (const sub of customer.subscriptions.data) {
    const price = sub.items.data[0].price;
    db.prepare(`UPDATE members SET customer_id = ?, subscription_id = ?, price_id = ?, status = ?, trial_end = ?, card = ?,
      attribution = ? WHERE email = ?`).run(
      customer.id, sub.id, price.id, sub.status, sub.trial_end, sub.default_payment_method.card.last4,
      sub.metadata.attribution_url ?? null, customer.email);
  }
}

// saveCard is Ghost's handler for a completed setup checkout.
async function saveCard(session) {
  const intent = await stripe.setupIntents.retrieve(session.setup_intent);
  const m = db.prepare("SELECT * FROM members WHERE customer_id = ?").get(intent.metadata.customer_id);
  if (!m) return;
  await stripe.paymentMethods.attach(intent.payment_method, { customer: m.customer_id });
  await stripe.subscriptions.update(m.subscription_id, { default_payment_method: intent.payment_method });
  const pm = await stripe.paymentMethods.retrieve(intent.payment_method);
  db.prepare("UPDATE members SET card = ? WHERE id = ?").run(`${pm.card.brand} ${pm.card.last4} (${pm.id})`, m.id);
}

async function webhook(req, raw) {
  let event;
  try {
    event = stripe.webhooks.constructEvent(raw, String(req.headers["stripe-signature"] ?? ""), webhookSecret);
  } catch (err) {
    throw new HttpError(400, `webhook signature: ${err.message}`);
  }
  const obj = event.data.object;
  db.prepare("INSERT INTO events (type, object_id) VALUES (?, ?)").run(event.type, obj.id);
  if (event.type === "checkout.session.completed" && obj.mode === "subscription") await linkCustomer(obj);
  if (event.type === "checkout.session.completed" && obj.mode === "setup") await saveCard(obj);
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
    const info = db.prepare("INSERT INTO members (email) VALUES (?)").run(body().email);
    return { id: Number(info.lastInsertRowid) };
  }
  if (m === "POST" && url.pathname === "/checkout") return checkout(body());
  if (m === "GET" && url.pathname === "/checkout/success") {
    const session = await stripe.checkout.sessions.retrieve(url.searchParams.get("session_id"));
    const row = db.prepare("SELECT * FROM members WHERE customer_id = ?").get(session.customer);
    return { email: row.email, status: row.status, trial_end: row.trial_end, card: row.card, attribution: row.attribution };
  }
  if (parts[0] === "members" && parts.length === 2 && m === "GET") return member(parts[1]);
  if (parts[0] === "members" && parts.length === 3 && parts[2] === "card" && m === "POST") return updateCard(parts[1]);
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
