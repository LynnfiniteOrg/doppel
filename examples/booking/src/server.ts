// HTTP API: sign up, list slots, book, pay, cancel, plus the Stripe webhook.
import { randomUUID } from "node:crypto";
import { createServer, type IncomingMessage, type ServerResponse } from "node:http";
import { open, type DB, type Row } from "./db.ts";

const db = await open();
let stripe: ReturnType<typeof import("./services.ts").stripeClient>;
let mail: ReturnType<typeof import("./services.ts").mailClient>;
let smtp: Awaited<ReturnType<typeof import("./services.ts").smtpTransport>>;
let sms: ReturnType<typeof import("./services.ts").smsClient>;
let validateSMSRequest: typeof import("twilio").default.validateRequest;
let mailFrom: string, smsAuthToken: string, smsFrom: string;
let servicesReady: Promise<void> | undefined;

// Database readiness and read-only routes do not need payment or messaging SDKs. Initialize
// providers once on the first business request; concurrent requests share the same promise.
function withServices<T>(handle: () => Promise<T>): Promise<T> {
  return (servicesReady ??= (async () => {
    const clients = await import("./services.ts");
    stripe = clients.stripeClient();
    mail = clients.mailClient();
    smtp = await clients.smtpTransport();
    sms = clients.smsClient();
    ({ mailFrom, smsAuthToken, smsFrom } = clients);
    validateSMSRequest = clients.validateSMSRequest;
  })()).then(handle);
}
const webhookSecret = process.env.STRIPE_WEBHOOK_SECRET ?? "whsec_missing";
const publicUrl = process.env.PUBLIC_URL ?? `http://127.0.0.1:${process.env.PORT ?? 3000}`;
const smsCallbackUrl = `${publicUrl}/webhooks/twilio`;

class HttpError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

function now(): string {
  return new Date().toISOString();
}

async function sendMail(to: string, subject: string, text: string): Promise<void> {
  if (smtp) {
    await smtp.sendMail({ from: mailFrom, to, subject, text });
    return;
  }
  const { error } = await mail.emails.send({ from: mailFrom, to, subject, text });
  if (error) throw new Error(`mail: ${error.message}`);
}

// Texts a booking's user, if they gave a phone number, and keeps the message's delivery status,
// which Twilio's status callbacks update. A text that can't be sent doesn't fail the request.
async function sendSms(userId: unknown, bookingId: string, body: string): Promise<void> {
  const user = await db.get("SELECT phone FROM users WHERE id = ?", [userId]);
  if (!user?.phone) return;
  try {
    const message = await sms.messages.create({ to: String(user.phone), from: smsFrom, body, statusCallback: smsCallbackUrl });
    const at = now();
    await db.run("INSERT INTO sms_messages (sid, booking_id, to_number, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)", [message.sid, bookingId, user.phone, message.status, at, at]);
  } catch (err) {
    console.error(`sms: ${(err as Error).message}`);
  }
}

async function bookingById(id: string, store: DB = db): Promise<Row> {
  const booking = await store.get("SELECT * FROM bookings WHERE id = ?", [id]);
  if (!booking) throw new HttpError(404, "booking not found");
  return booking;
}

async function signUp(body: Row): Promise<[number, unknown]> {
  const email = String(body.email ?? "").trim().toLowerCase();
  const name = String(body.name ?? "").trim();
  const phone = body.phone == null ? null : String(body.phone).trim();
  if (!email.includes("@") || !name) throw new HttpError(400, "email and name are required");
  if (phone !== null && !/^\+[1-9]\d{6,14}$/.test(phone)) throw new HttpError(400, "phone must be in E.164 format, such as +12025550142");
  if (await db.get("SELECT id FROM users WHERE email = ?", [email])) throw new HttpError(409, "email already registered");
  const user = { id: randomUUID(), email, name, phone, created_at: now() };
  await db.run("INSERT INTO users (id, email, name, phone, created_at) VALUES (?, ?, ?, ?, ?)", [user.id, user.email, user.name, user.phone, user.created_at]);
  await sendMail(email, "Welcome to Booking", `Hi ${name}, your account is ready.`);
  return [201, user];
}

async function listSlots(query: URLSearchParams): Promise<[number, unknown]> {
  const limit = Math.min(Number(query.get("limit") ?? 20) || 20, 100);
  const params: unknown[] = [now()];
  let where = "s.status = 'open' AND s.starts_at > ?";
  if (query.get("room_id")) {
    where += " AND s.room_id = ?";
    params.push(query.get("room_id"));
  }
  const slots = await db.all(
    `SELECT s.id, s.room_id, r.name AS room_name, s.starts_at, r.price_cents
     FROM slots s JOIN rooms r ON r.id = s.room_id
     WHERE ${where} ORDER BY s.starts_at, s.id LIMIT ${limit}`,
    params,
  );
  return [200, { slots }];
}

async function book(body: Row): Promise<[number, unknown]> {
  const userId = String(body.user_id ?? "");
  const slotId = String(body.slot_id ?? "");
  const booking = await db.tx(async (tx) => {
    if (!(await tx.get("SELECT id FROM users WHERE id = ?", [userId]))) throw new HttpError(404, "user not found");
    const slot = await tx.get("SELECT s.id, r.price_cents FROM slots s JOIN rooms r ON r.id = s.room_id WHERE s.id = ?", [slotId]);
    if (!slot) throw new HttpError(404, "slot not found");
    if ((await tx.run("UPDATE slots SET status = 'booked' WHERE id = ? AND status = 'open'", [slotId])) === 0) {
      throw new HttpError(409, "slot already booked");
    }
    const row = { id: randomUUID(), user_id: userId, slot_id: slotId, status: "pending", amount_cents: Number(slot.price_cents), created_at: now() };
    await tx.run(
      "INSERT INTO bookings (id, user_id, slot_id, status, amount_cents, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
      [row.id, row.user_id, row.slot_id, row.status, row.amount_cents, row.created_at, row.created_at],
    );
    return row;
  });
  const intent = await stripe.paymentIntents.create({
    amount: booking.amount_cents,
    currency: "usd",
    automatic_payment_methods: { enabled: true, allow_redirects: "never" },
    metadata: { booking_id: booking.id },
  });
  await db.run("UPDATE bookings SET payment_intent_id = ? WHERE id = ?", [intent.id, booking.id]);
  await sendSms(userId, booking.id, `Booking ${booking.id} received. Pay to confirm your slot.`);
  return [201, { booking: await bookingById(booking.id), client_secret: intent.client_secret }];
}

async function pay(id: string, body: Row): Promise<[number, unknown]> {
  const booking = await bookingById(id);
  if (booking.status !== "pending") throw new HttpError(409, `booking is ${booking.status}`);
  const intent = await stripe.paymentIntents.confirm(String(booking.payment_intent_id), {
    payment_method: String(body.payment_method ?? "pm_card_visa"),
  });
  return [200, { booking: await bookingById(id), payment_status: intent.status }];
}

async function cancel(id: string): Promise<[number, unknown]> {
  const booking = await bookingById(id);
  if (booking.status === "cancelled") throw new HttpError(409, "booking is already cancelled");
  await db.tx(async (tx) => {
    await tx.run("UPDATE bookings SET status = 'cancelled', updated_at = ? WHERE id = ?", [now(), id]);
    await tx.run("UPDATE slots SET status = 'open' WHERE id = ?", [booking.slot_id]);
  });
  if (booking.status === "paid") {
    await stripe.refunds.create({ payment_intent: String(booking.payment_intent_id) });
  }
  await sendSms(booking.user_id, id, `Booking ${id} is cancelled.`);
  return [200, { booking: await bookingById(id) }];
}

async function userEmail(userId: unknown): Promise<string> {
  const user = await db.get("SELECT email FROM users WHERE id = ?", [userId]);
  return String(user?.email);
}

async function webhook(req: IncomingMessage, raw: string): Promise<[number, unknown]> {
  let event: ReturnType<typeof stripe.webhooks.constructEvent>;
  try {
    event = stripe.webhooks.constructEvent(raw, String(req.headers["stripe-signature"] ?? ""), webhookSecret);
  } catch (err) {
    throw new HttpError(400, `webhook signature: ${(err as Error).message}`);
  }
  if (event.type === "payment_intent.succeeded") {
    const booking = await db.get("SELECT * FROM bookings WHERE payment_intent_id = ?", [event.data.object.id]);
    if (booking && booking.status === "pending") {
      await db.run("UPDATE bookings SET status = 'paid', updated_at = ? WHERE id = ?", [now(), booking.id]);
      const { writeReceipt } = await import("./receipts.ts");
      await writeReceipt(booking, now());
      const { storeInvoice } = await import("./invoices.ts");
      await storeInvoice(booking, now());
      await sendMail(await userEmail(booking.user_id), "Booking confirmed", `Your booking ${booking.id} is paid and confirmed.`);
    }
  } else if (event.type === "charge.refunded") {
    const booking = await db.get("SELECT * FROM bookings WHERE payment_intent_id = ?", [event.data.object.payment_intent]);
    if (booking) {
      await sendMail(await userEmail(booking.user_id), "Refund issued", `We refunded ${booking.amount_cents} cents for booking ${booking.id}.`);
    }
  }
  return [200, { received: true }];
}

// Twilio's status callbacks: signed with the auth token over the callback URL and the form fields,
// which the Twilio SDK checks.
async function smsWebhook(req: IncomingMessage, raw: string): Promise<[number, unknown]> {
  const params = Object.fromEntries(new URLSearchParams(raw));
  if (!validateSMSRequest(smsAuthToken, String(req.headers["x-twilio-signature"] ?? ""), smsCallbackUrl, params)) {
    throw new HttpError(403, "invalid Twilio signature");
  }
  await db.run("UPDATE sms_messages SET status = ?, updated_at = ? WHERE sid = ?", [params.MessageStatus, now(), params.MessageSid]);
  return [200, { received: true }];
}

async function route(req: IncomingMessage, raw: string): Promise<[number, unknown]> {
  const url = new URL(req.url ?? "/", "http://localhost");
  const parts = url.pathname.split("/").filter(Boolean);
  const body = (): Row => {
    try {
      return raw ? JSON.parse(raw) : {};
    } catch {
      throw new HttpError(400, "body must be JSON");
    }
  };
  const method = req.method ?? "GET";
  if (method === "GET" && url.pathname === "/health") return [200, { ok: true }];
  if (method === "GET" && url.pathname === "/slots") return listSlots(url.searchParams);
  if (parts[0] === "bookings" && parts.length === 2 && method === "GET") return [200, { booking: await bookingById(parts[1]) }];
  if (method === "POST" && url.pathname === "/users") return withServices(() => signUp(body()));
  if (method === "POST" && url.pathname === "/bookings") return withServices(() => book(body()));
  if (parts[0] === "bookings" && parts[2] === "pay" && method === "POST") return withServices(() => pay(parts[1], body()));
  if (parts[0] === "bookings" && parts[2] === "cancel" && method === "POST") return withServices(() => cancel(parts[1]));
  if (method === "POST" && url.pathname === "/webhooks/stripe") return withServices(() => webhook(req, raw));
  if (method === "POST" && url.pathname === "/webhooks/twilio") return withServices(() => smsWebhook(req, raw));
  throw new HttpError(404, "not found");
}

async function handle(req: IncomingMessage, res: ServerResponse): Promise<void> {
  const chunks: Buffer[] = [];
  for await (const chunk of req) chunks.push(chunk as Buffer);
  let status: number;
  let payload: unknown;
  try {
    [status, payload] = await route(req, Buffer.concat(chunks).toString("utf8"));
  } catch (err) {
    status = err instanceof HttpError ? err.status : 500;
    payload = { error: (err as Error).message };
    if (status === 500) console.error(err);
  }
  res.writeHead(status, { "content-type": "application/json" });
  res.end(JSON.stringify(payload));
}

const port = Number(process.env.PORT ?? 3000);
const server = createServer((req, res) => void handle(req, res));
server.listen(port, "127.0.0.1", () => console.log(`booking listening on http://127.0.0.1:${port}`));

for (const signal of ["SIGINT", "SIGTERM"] as const) {
  process.on(signal, () => {
    server.close();
    server.closeAllConnections();
    void db.close().then(() => process.exit(0));
  });
}
