// A shop that takes orders with the stock official SDKs, constructed as their READMEs show and
// nothing more: no host, base URL, endpoint, agent or custom HTTP client. Under doppel each SDK's
// calls to its provider's real host (api.stripe.com, api.resend.com, api.twilio.com,
// verify.twilio.com, invoices.s3.us-east-1.amazonaws.com) reach that run's fake.
import { createServer } from "node:http";
import { DatabaseSync } from "node:sqlite";
import Stripe from "stripe";
import { Resend } from "resend";
import twilio from "twilio";
import { S3Client, PutObjectCommand, GetObjectCommand, ListObjectsV2Command } from "@aws-sdk/client-s3";

const stripe = new Stripe(process.env.STRIPE_SECRET_KEY);
const resend = new Resend(process.env.RESEND_API_KEY);
const sms = twilio(process.env.TWILIO_ACCOUNT_SID, process.env.TWILIO_AUTH_TOKEN);
const s3 = new S3Client({ region: process.env.AWS_REGION });

const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec(`CREATE TABLE IF NOT EXISTS orders (id INTEGER PRIMARY KEY, name TEXT, email TEXT, phone TEXT,
  amount INTEGER, customer TEXT, payment_intent TEXT, email_id TEXT, message TEXT, verification TEXT, invoice TEXT)`);

const AMOUNT = 1200;

async function order({ name, email, phone }) {
  const customer = await stripe.customers.create({ name, email });
  const intent = await stripe.paymentIntents.create({ amount: AMOUNT, currency: "eur", customer: customer.id });
  const { data: mail, error } = await resend.emails.send({
    from: "shop@example.com", to: email, subject: "Your order", text: `Thank you, ${name}: ${AMOUNT / 100} EUR.`,
  });
  if (error) throw new Error(`resend: ${error.message}`);
  const message = await sms.messages.create({ to: phone, from: "+15005550006", body: `Order placed for ${name}` });
  const verification = await sms.verify.v2.services(process.env.TWILIO_VERIFY_SID).verifications.create({ to: phone, channel: "sms" });
  const { lastInsertRowid: id } = db.prepare("INSERT INTO orders (name, email, phone, amount, customer, payment_intent, email_id, message, verification) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)")
    .run(name, email, phone, AMOUNT, customer.id, intent.id, mail.id, message.sid, verification.sid);
  const key = `orders/${id}.txt`;
  await s3.send(new PutObjectCommand({ Bucket: "invoices", Key: key, Body: `${name}\t${AMOUNT}\n`, ContentType: "text/plain" }));
  const back = await (await s3.send(new GetObjectCommand({ Bucket: "invoices", Key: key }))).Body.transformToString();
  db.prepare("UPDATE orders SET invoice = ? WHERE id = ?").run(back.trim(), id);
  return { id: Number(id), customer: customer.id, payment_intent: intent.id, email: mail.id, message: message.sid, status: intent.status };
}

createServer(async (req, res) => {
  const send = (status, v) => { res.writeHead(status, { "content-type": "application/json" }); res.end(JSON.stringify(v)); };
  try {
    if (req.url === "/health") return send(200, { ok: true });
    if (req.method === "POST" && req.url === "/orders") {
      let raw = "";
      for await (const chunk of req) raw += chunk;
      return send(201, await order(JSON.parse(raw)));
    }
    if (req.method === "GET" && req.url === "/invoices") {
      const list = await s3.send(new ListObjectsV2Command({ Bucket: "invoices" }));
      return send(200, (list.Contents ?? []).map((o) => o.Key));
    }
    send(404, { error: "not found" });
  } catch (e) {
    send(500, { error: String(e?.message ?? e) });
  }
}).listen(Number(process.env.PORT));
