import crypto from "node:crypto";
import { createServer } from "node:http";
import { DatabaseSync } from "node:sqlite";
import nodemailer from "nodemailer";

const db = new DatabaseSync(process.env.DATABASE_PATH);
const mailer = nodemailer.createTransport({
  host: process.env.SMTP_HOST,
  port: Number(process.env.SMTP_PORT),
  secure: false,
  ignoreTLS: true,
});

async function sendSMS(to, body) {
  const sid = process.env.TWILIO_ACCOUNT_SID;
  const auth = Buffer.from(`${sid}:${process.env.TWILIO_AUTH_TOKEN}`).toString("base64");
  const res = await fetch(`${process.env.TWILIO_API_BASE}/2010-04-01/Accounts/${sid}/Messages.json`, {
    method: "POST",
    headers: {
      Authorization: `Basic ${auth}`,
      "Content-Type": "application/x-www-form-urlencoded",
    },
    body: new URLSearchParams({ To: to, From: "+15005550006", Body: body }).toString(),
  });
  if (!res.ok) throw new Error(`twilio: ${res.status} ${await res.text()}`);
  return res.json();
}

async function sendDelayedNotifications(jobId) {
  const hookRes = await fetch(`${process.env.WEBHOOK_BASE}/events`, {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-Event": "order.done" },
    body: JSON.stringify({ event: "order.done", job_id: jobId }),
  });
  if (!hookRes.ok) throw new Error(`webhook: ${hookRes.status}`);

  const slackRes = await fetch(process.env.SLACK_WEBHOOK_URL, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ text: `job ${jobId} finished` }),
  });
  if (!slackRes.ok) throw new Error(`slack: ${slackRes.status}`);

  db.prepare("UPDATE jobs SET status = 'done' WHERE id = ?").run(jobId);
}

const server = createServer((req, res) => {
  let raw = "";
  req.on("data", (c) => (raw += c));
  req.on("end", async () => {
    const json = (status, data) => {
      res.writeHead(status, { "Content-Type": "application/json" });
      res.end(JSON.stringify(data));
    };
    try {
      const url = new URL(req.url, "http://app");
      const body = raw ? JSON.parse(raw) : {};
      if (req.method === "GET" && url.pathname === "/health") return json(200, { ok: true });
      if (req.method === "POST" && url.pathname === "/magic-link") {
        const token = crypto.randomBytes(8).toString("hex");
        db.prepare("INSERT OR REPLACE INTO users (email, token, verified) VALUES (?, ?, 0)").run(body.email, token);
        await mailer.sendMail({
          from: "auth@app.test",
          to: body.email,
          subject: "Your magic sign-in link",
          text: `Sign in: https://app.test/verify?token=${token}`,
        });
        return json(200, { sent: true });
      }
      if (req.method === "POST" && url.pathname === "/verify") {
        const row = db.prepare("SELECT email FROM users WHERE token = ?").get(body.token);
        if (!row) return json(401, { error: "invalid token" });
        db.prepare("UPDATE users SET verified = 1 WHERE email = ?").run(row.email);
        return json(200, { verified: true, email: row.email });
      }
      if (req.method === "POST" && url.pathname === "/send-otp") {
        const code = String(crypto.randomInt(100000, 999999));
        await sendSMS(body.to, `Your OTP is ${code}`);
        return json(200, { sent: true });
      }
      if (req.method === "POST" && url.pathname === "/delayed-notify") {
        const { lastInsertRowid } = db.prepare("INSERT INTO jobs (status) VALUES ('pending')").run();
        const jobId = Number(lastInsertRowid);
        setTimeout(() => {
          sendDelayedNotifications(jobId).catch((err) => console.error(err));
        }, 1200);
        return json(202, { job_id: jobId, status: "pending" });
      }
      if (req.method === "GET" && url.pathname === "/users") {
        return json(200, { users: db.prepare("SELECT email, verified FROM users ORDER BY email").all() });
      }
      return json(404, { error: "not found" });
    } catch (err) {
      return json(500, { error: String(err) });
    }
  });
});

server.listen(Number(process.env.PORT), () => console.log("INBOX_APP_READY"));
