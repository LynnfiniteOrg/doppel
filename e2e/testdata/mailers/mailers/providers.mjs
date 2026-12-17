// Each provider's sending API, spoken with fetch as its official SDK speaks it, so the fixture
// needs no packages beyond the booking app's. MAIL_PROVIDER picks one; MAIL_API_URL is its fake,
// unless the app stored another base URL (useBase).
let BASE = process.env.MAIL_API_URL;
export function useBase(url) { BASE = url; }
const DOMAIN = "mg.example.com";

async function check(res) {
  const text = await res.text();
  if (!res.ok) throw new Error(`${res.status} ${text}`);
  return text;
}

// An email is { from, to: [..], subject, text, html, tag, vars, attachment: {filename, type, content} }.
// A batch is { from, to: [{email, name, unsubscribe}], subject, html } with {{name}} in subject and html.
const mailgun = {
  auth: "Basic " + Buffer.from("api:key-doppel").toString("base64"),
  async send(m) {
    const form = new FormData();
    form.append("from", m.from);
    for (const to of m.to) form.append("to", to);
    form.append("subject", m.subject);
    form.append("text", m.text);
    form.append("html", m.html);
    form.append("o:tag", m.tag);
    for (const [k, v] of Object.entries(m.vars)) form.append(`v:${k}`, String(v));
    if (m.attachment) form.append("attachment", new Blob([m.attachment.content], { type: m.attachment.type }), m.attachment.filename);
    const res = await fetch(`${BASE}/v3/${DOMAIN}/messages`, { method: "POST", headers: { Authorization: this.auth }, body: form });
    return JSON.parse(await check(res)).id;
  },
  async batch(b) {
    const form = new URLSearchParams();
    form.append("from", b.from);
    for (const r of b.to) form.append("to", r.email);
    form.append("subject", b.subject.replaceAll("{{name}}", "%recipient.name%"));
    form.append("html", b.html.replaceAll("{{name}}", "%recipient.name%"));
    form.append("o:tag", "newsletter");
    form.append("h:List-Unsubscribe", "<%recipient.unsubscribe%>");
    form.append("recipient-variables", JSON.stringify(Object.fromEntries(b.to.map((r) => [r.email, { name: r.name, unsubscribe: r.unsubscribe }]))));
    const res = await fetch(`${BASE}/v3/${DOMAIN}/messages`, { method: "POST", headers: { Authorization: this.auth }, body: form });
    return [JSON.parse(await check(res)).id];
  },
  // deliveries pages through the delivered events, as Ghost reads them back, and returns them with
  // the link to the page after them, which the app keeps to resume from.
  async deliveries() {
    const out = [];
    let url = `${BASE}/v3/${DOMAIN}/events?` + new URLSearchParams({ event: "delivered", ascending: "yes", limit: "2" });
    for (let i = 0; i < 20; i++) {
      const page = JSON.parse(await check(await fetch(url, { headers: { Authorization: this.auth } })));
      if (page.items.length === 0) break;
      for (const e of page.items) out.push({ recipient: e.recipient, event: e.event, message_id: e.message.headers["message-id"] });
      url = page.paging.next;
    }
    return { list: out, next: url };
  },
};

// The {email, name} object SendGrid takes for "Name <email>".
function sgAddress(a) {
  const m = /^(.*?)\s*<([^>]+)>$/.exec(a);
  return m ? { email: m[2], name: m[1] } : { email: a };
}

const sendgrid = {
  async post(body) {
    const res = await fetch(`${BASE}/v3/mail/send`, {
      method: "POST", headers: { Authorization: "Bearer SG.doppel", "Content-Type": "application/json" }, body: JSON.stringify(body),
    });
    await check(res);
    return res.headers.get("x-message-id");
  },
  send(m) {
    return this.post({
      personalizations: [{ to: m.to.map(sgAddress), custom_args: Object.fromEntries(Object.entries(m.vars).map(([k, v]) => [k, String(v)])) }],
      from: sgAddress(m.from), subject: m.subject,
      content: [{ type: "text/plain", value: m.text }, { type: "text/html", value: m.html }],
      categories: [m.tag],
      attachments: m.attachment ? [{ content: Buffer.from(m.attachment.content).toString("base64"), type: m.attachment.type, filename: m.attachment.filename }] : undefined,
    });
  },
  async batch(b) {
    return [await this.post({
      personalizations: b.to.map((r) => ({
        to: [{ email: r.email }], substitutions: { "-name-": r.name }, headers: { "List-Unsubscribe": `<${r.unsubscribe}>` },
      })),
      from: sgAddress(b.from), subject: b.subject.replaceAll("{{name}}", "-name-"),
      content: [{ type: "text/html", value: b.html.replaceAll("{{name}}", "-name-") }], categories: ["newsletter"],
    })];
  },
};

const postmark = {
  async post(path, body) {
    const res = await fetch(`${BASE}${path}`, {
      method: "POST",
      headers: { "X-Postmark-Server-Token": "server-token", "Content-Type": "application/json", Accept: "application/json" },
      body: JSON.stringify(body),
    });
    return JSON.parse(await check(res));
  },
  async send(m) {
    const out = await this.post("/email", {
      From: m.from, To: m.to.join(", "), Subject: m.subject, TextBody: m.text, HtmlBody: m.html, Tag: m.tag,
      Metadata: Object.fromEntries(Object.entries(m.vars).map(([k, v]) => [k, String(v)])),
      Attachments: m.attachment ? [{ Name: m.attachment.filename, Content: Buffer.from(m.attachment.content).toString("base64"), ContentType: m.attachment.type }] : undefined,
    });
    return out.MessageID;
  },
  async batch(b) {
    const results = await this.post("/email/batch", b.to.map((r) => ({
      From: b.from, To: r.email, Subject: b.subject.replaceAll("{{name}}", r.name), HtmlBody: b.html.replaceAll("{{name}}", r.name),
      Tag: "newsletter", MessageStream: "broadcast", Headers: [{ Name: "List-Unsubscribe", Value: `<${r.unsubscribe}>` }],
    })));
    for (const r of results) if (r.ErrorCode !== 0) throw new Error(`${r.ErrorCode} ${r.Message}`);
    return results.map((r) => r.MessageID);
  },
};

// SES: welcomes through the v2 API's JSON, the newsletter through the v1 query API, one email per
// user. The SDKs sign with Signature V4; the fake checks that a request is signed, not the
// signature, so a fixed one stands in for it here.
const ses = {
  auth: "AWS4-HMAC-SHA256 Credential=AKIDOPPEL/20260105/us-east-1/ses/aws4_request, SignedHeaders=host;x-amz-date, Signature=0",
  async send(m) {
    const res = await fetch(`${BASE}/v2/email/outbound-emails`, {
      method: "POST", headers: { Authorization: this.auth, "Content-Type": "application/json" },
      body: JSON.stringify({
        FromEmailAddress: m.from, Destination: { ToAddresses: m.to },
        EmailTags: [{ Name: "kind", Value: m.tag }, ...Object.entries(m.vars).map(([k, v]) => ({ Name: k, Value: String(v) }))],
        Content: { Simple: {
          Subject: { Data: m.subject }, Body: { Text: { Data: m.text }, Html: { Data: m.html } },
          Attachments: m.attachment ? [{ FileName: m.attachment.filename, ContentType: m.attachment.type, RawContent: Buffer.from(m.attachment.content).toString("base64") }] : undefined,
        } },
      }),
    });
    return JSON.parse(await check(res)).MessageId;
  },
  async batch(b) {
    const ids = [];
    for (const r of b.to) {
      const form = new URLSearchParams({
        Action: "SendEmail", Version: "2010-12-01", Source: b.from, "Destination.ToAddresses.member.1": r.email,
        "Message.Subject.Data": b.subject.replaceAll("{{name}}", r.name), "Message.Body.Html.Data": b.html.replaceAll("{{name}}", r.name),
        "Tags.member.1.Name": "kind", "Tags.member.1.Value": "newsletter",
      });
      const res = await fetch(`${BASE}/`, { method: "POST", headers: { Authorization: this.auth, "Content-Type": "application/x-www-form-urlencoded" }, body: form });
      ids.push(/<MessageId>([^<]+)<\/MessageId>/.exec(await check(res))[1]);
    }
    return ids;
  },
};

export const providers = { mailgun, sendgrid, postmark, ses };
