// Each provider as the desk speaks it, with fetch and node:crypto only: sending the ticket email
// (returning the Message-ID a reply's In-Reply-To names), and receiving a reply (checking the
// provider's authentication, then reading the fields the desk needs).
import { createHmac, createPublicKey, timingSafeEqual, verify } from "node:crypto";

const API = process.env.MAIL_API_URL;
const REPLY_DOMAIN = "in.desk.test";

async function check(res) {
  const text = await res.text();
  if (!res.ok) throw new Error(`${res.status} ${text}`);
  return text;
}

// formOf reads a urlencoded or multipart body as the platform's FormData.
function formOf(headers, raw) {
  return new Request("http://desk.invalid/", { method: "POST", headers: { "content-type": headers["content-type"] }, body: raw }).formData();
}

function same(a, b) {
  const x = Buffer.from(String(a ?? "")), y = Buffer.from(String(b ?? ""));
  return x.length === y.length && timingSafeEqual(x, y);
}

const mailgun = {
  async send(t) {
    const form = new URLSearchParams({ from: "Desk <desk@mg.desk.test>", to: t.email, subject: t.subject, text: `We got your request: ${t.subject}` });
    form.append("h:Reply-To", `reply+${t.token}@${REPLY_DOMAIN}`);
    const res = await fetch(`${API}/v3/mg.desk.test/messages`, {
      method: "POST", headers: { Authorization: "Basic " + Buffer.from("api:key-desk").toString("base64") }, body: form,
    });
    return JSON.parse(await check(res)).id; // the Message-Id Mailgun gives the email
  },
  // A route post is signed: HMAC-SHA256 of timestamp and token with the webhook signing key.
  async receive(headers, raw) {
    const form = await formOf(headers, raw);
    const expected = createHmac("sha256", process.env.MAILGUN_SIGNING_KEY).update(form.get("timestamp") + form.get("token")).digest("hex");
    if (!same(expected, form.get("signature"))) return null;
    return { recipient: form.get("recipient"), from: form.get("from"), subject: form.get("subject"), text: form.get("stripped-text"), inReplyTo: form.get("In-Reply-To") };
  },
};

// The reply above the quoted email, for providers that send only the full text.
function unquoted(text) {
  const lines = [];
  for (const line of text.split("\n")) {
    if (/^On .* wrote:$/.test(line) || line.startsWith(">")) break;
    lines.push(line);
  }
  return lines.join("\n");
}

function basicAuthOk(headers, user, password) {
  const m = /^Basic (.+)$/.exec(headers.authorization ?? "");
  return !!m && same(Buffer.from(m[1], "base64").toString(), `${user}:${password}`);
}

const sendgrid = {
  // SendGrid's own Message-ID is never told to the app, so the desk writes its own to thread by.
  async send(t) {
    const messageId = `<ticket-${t.id}@desk.test>`;
    const res = await fetch(`${API}/v3/mail/send`, {
      method: "POST", headers: { Authorization: "Bearer SG.desk", "Content-Type": "application/json" },
      body: JSON.stringify({
        personalizations: [{ to: [{ email: t.email }] }], from: { email: "desk@desk.test", name: "Desk" },
        reply_to: { email: `reply+${t.token}@${REPLY_DOMAIN}` }, subject: t.subject,
        content: [{ type: "text/plain", value: `We got your request: ${t.subject}` }], headers: { "Message-ID": messageId },
      }),
    });
    await check(res);
    return messageId;
  },
  // Inbound Parse posts carry the URL's basic auth and, with a security policy, an ECDSA
  // signature of the timestamp and the raw body.
  async receive(headers, raw) {
    if (!basicAuthOk(headers, "desk", process.env.SENDGRID_INBOUND_PASSWORD)) return null;
    const key = createPublicKey({ key: Buffer.from(process.env.SENDGRID_PUBLIC_KEY, "base64"), format: "der", type: "spki" });
    const signed = Buffer.concat([Buffer.from(headers["x-twilio-email-event-webhook-timestamp"] ?? ""), raw]);
    const signature = Buffer.from(headers["x-twilio-email-event-webhook-signature"] ?? "", "base64");
    if (!verify("sha256", signed, key, signature)) return null;
    const form = await formOf(headers, raw);
    const inReplyTo = /^In-Reply-To: (.*)$/m.exec(form.get("headers"))?.[1];
    return { recipient: JSON.parse(form.get("envelope")).to[0], from: form.get("from"), subject: form.get("subject"), text: unquoted(form.get("text")), inReplyTo };
  },
};

const postmark = {
  // Postmark's messages carry the Message-ID <MessageID@mtasv.net>, from the MessageID it answers.
  async send(t) {
    const res = await fetch(`${API}/email`, {
      method: "POST", headers: { "X-Postmark-Server-Token": "desk-token", "Content-Type": "application/json", Accept: "application/json" },
      body: JSON.stringify({ From: "Desk <desk@desk.test>", To: t.email, ReplyTo: `reply+${t.token}@${REPLY_DOMAIN}`, Subject: t.subject, TextBody: `We got your request: ${t.subject}` }),
    });
    return `<${JSON.parse(await check(res)).MessageID}@mtasv.net>`;
  },
  // Postmark signs nothing: the webhook URL's basic auth is the check. The token is MailboxHash.
  async receive(headers, raw) {
    if (!basicAuthOk(headers, "desk", process.env.POSTMARK_INBOUND_PASSWORD)) return null;
    const m = JSON.parse(raw);
    const inReplyTo = m.Headers.find((h) => h.Name === "In-Reply-To")?.Value;
    return { recipient: `reply+${m.MailboxHash}@${REPLY_DOMAIN}`, from: `${m.FromName} <${m.From}>`, subject: m.Subject, text: m.StrippedTextReply, inReplyTo };
  },
};

export const providers = { mailgun, sendgrid, postmark };
