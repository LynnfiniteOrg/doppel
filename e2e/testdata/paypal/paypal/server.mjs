// A booking site that takes payment with PayPal Checkout: an order with the stay as its item, the
// buyer's approval on PayPal (redirected back to /paypal/return), capture, refunds, and webhooks
// verified through PayPal's verify-webhook-signature.
import { createServer } from "node:http";
import { openDb, paypal } from "./common.mjs";

const db = openDb();
const BASE = process.env.BASE_URL;
const NIGHTLY = "60.00";

class HttpError extends Error {
  constructor(status, message) { super(message); this.status = status; }
}

function money(value) { return { currency_code: "USD", value }; }

function total(nights) { return (Number(NIGHTLY) * nights).toFixed(2); }

async function book({ guest, nights }) {
  const amount = total(nights);
  const { lastInsertRowid: id } = db.prepare("INSERT INTO bookings (guest, amount, status) VALUES (?, ?, 'pending')").run(guest, amount);
  const { status, body } = await paypal("POST", "/v2/checkout/orders", {
    intent: "CAPTURE",
    purchase_units: [{
      reference_id: `booking-${id}`, invoice_id: `BOOKING-${id}`, custom_id: guest,
      amount: { ...money(amount), breakdown: { item_total: money(amount) } },
      items: [{ name: "Night", quantity: String(nights), unit_amount: money(NIGHTLY), category: "DIGITAL_GOODS" }],
    }],
    payment_source: { paypal: { experience_context: {
      brand_name: "Bookings", user_action: "PAY_NOW", shipping_preference: "NO_SHIPPING",
      return_url: `${BASE}/paypal/return`, cancel_url: `${BASE}/paypal/cancel`,
    } } },
  }, { "PayPal-Request-Id": `booking-${id}`, Prefer: "return=representation" });
  if (status !== 201) throw new HttpError(502, `create order: ${status} ${JSON.stringify(body)}`);
  db.prepare("UPDATE bookings SET order_id = ? WHERE id = ?").run(body.id, id);
  return { id: Number(id), approve: body.links.find((l) => l.rel === "payer-action").href };
}

async function returned(token) {
  const booking = db.prepare("SELECT * FROM bookings WHERE order_id = ?").get(token);
  if (!booking) throw new HttpError(404, "no such order");
  const { status, body } = await paypal("POST", `/v2/checkout/orders/${token}/capture`, undefined, { "PayPal-Request-Id": `capture-${booking.id}` });
  if (status === 422) {
    db.prepare("UPDATE bookings SET status = ? WHERE id = ?").run(body.details[0].issue, booking.id);
    return { id: booking.id, status: body.details[0].issue };
  }
  if (status !== 201) throw new HttpError(502, `capture: ${status} ${JSON.stringify(body)}`);
  const capture = body.purchase_units[0].payments.captures[0];
  db.prepare("UPDATE bookings SET status = ?, capture_id = ? WHERE id = ?").run(capture.status, capture.id, booking.id);
  return { id: booking.id, status: capture.status, net: capture.seller_receivable_breakdown?.net_amount.value };
}

async function cancelNight(id) {
  const booking = db.prepare("SELECT * FROM bookings WHERE id = ?").get(Number(id));
  const { status, body } = await paypal("POST", `/v2/payments/captures/${booking.capture_id}/refund`, { amount: money(NIGHTLY), note_to_payer: "One night cancelled" });
  if (status !== 201) throw new HttpError(502, `refund: ${status} ${JSON.stringify(body)}`);
  const refund = await paypal("GET", `/v2/payments/refunds/${body.id}`);
  db.prepare("UPDATE bookings SET refunded = ? WHERE id = ?").run(refund.body.amount.value, booking.id);
  return { refund: body.id, status: body.status };
}

async function webhook(req, raw, webhookId) {
  const h = req.headers;
  const event = JSON.parse(raw);
  const { body } = await paypal("POST", "/v1/notifications/verify-webhook-signature", {
    auth_algo: h["paypal-auth-algo"], cert_url: h["paypal-cert-url"], transmission_id: h["paypal-transmission-id"],
    transmission_sig: h["paypal-transmission-sig"], transmission_time: h["paypal-transmission-time"],
    webhook_id: webhookId, webhook_event: event,
  });
  if (body.verification_status !== "SUCCESS") throw new HttpError(400, "webhook signature does not verify");
  db.prepare("INSERT INTO events (webhook, type, resource_id, verified) VALUES (?, ?, ?, ?)").run(webhookId, event.event_type, event.resource.id, body.verification_status);
  return { received: true };
}

async function route(req, raw) {
  const url = new URL(req.url ?? "/", "http://localhost");
  const m = req.method;
  if (m === "GET" && url.pathname === "/health") return { ok: true };
  if (m === "POST" && url.pathname === "/webhooks/paypal") return webhook(req, raw, process.env.PAYPAL_WEBHOOK_ID);
  if (m === "POST" && url.pathname === "/webhooks/paypal-refunds") {
    return webhook(req, raw, db.prepare("SELECT value FROM settings WHERE key = 'refund_webhook'").get().value);
  }
  if (m === "POST" && url.pathname === "/bookings") return book(JSON.parse(raw));
  if (m === "GET" && url.pathname === "/paypal/return") return returned(url.searchParams.get("token"));
  if (m === "GET" && url.pathname === "/paypal/cancel") {
    db.prepare("UPDATE bookings SET status = 'cancelled' WHERE order_id = ?").run(url.searchParams.get("token"));
    return { cancelled: url.searchParams.get("token") };
  }
  const parts = url.pathname.split("/").filter(Boolean);
  if (m === "POST" && parts[0] === "bookings" && parts[2] === "cancel-night") return cancelNight(parts[1]);
  if (m === "GET" && parts[0] === "bookings" && parts.length === 2) {
    return db.prepare("SELECT * FROM bookings WHERE id = ?").get(Number(parts[1]));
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
