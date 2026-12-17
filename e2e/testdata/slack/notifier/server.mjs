// A deploy notifier installed in a Slack workspace with OAuth. It announces deploys through the Web
// API (JSON and form bodies, as Slack's SDKs send them), tells the deployer privately, attaches a
// changelog file, and also posts through incoming webhooks. It speaks Slack's wire protocol with
// fetch, as Slack's SDKs do.
import { createServer } from "node:http";
import { openDb } from "./common.mjs";

const db = openDb();
const SLACK = process.env.SLACK_URL;
const BASE = process.env.BASE_URL;
class HttpError extends Error {
  constructor(status, message) { super(message); this.status = status; }
}

function install() {
  const row = db.prepare("SELECT * FROM installs").get();
  if (!row) throw new HttpError(409, "not installed");
  return row;
}
const token = () => install().bot_token;

// slack calls a Web API method, with a JSON body or a form one, and throws on ok false.
async function slack(method, args, { form = false } = {}) {
  const headers = { Authorization: `Bearer ${token()}` };
  let body;
  if (form) {
    headers["Content-Type"] = "application/x-www-form-urlencoded";
    body = new URLSearchParams(Object.entries(args).map(([k, v]) => [k, typeof v === "object" ? JSON.stringify(v) : String(v)])).toString();
  } else {
    headers["Content-Type"] = "application/json; charset=utf-8";
    body = JSON.stringify(args);
  }
  const res = await fetch(`${SLACK}/api/${method}`, { method: "POST", headers, body });
  const out = await res.json();
  if (!out.ok) throw new HttpError(502, `${method}: ${out.error}`);
  return out;
}

async function webhook(url, message, asForm) {
  const res = await fetch(url, asForm
    ? { method: "POST", headers: { "Content-Type": "application/x-www-form-urlencoded" }, body: new URLSearchParams({ payload: JSON.stringify(message) }).toString() }
    : { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(message) });
  const text = await res.text();
  if (text !== "ok") throw new HttpError(502, `webhook: ${res.status} ${text}`);
}

function installLink() {
  const q = new URLSearchParams({
    client_id: process.env.SLACK_CLIENT_ID,
    scope: "chat:write,channels:read,channels:join,users:read,users:read.email,files:write,im:write,incoming-webhook",
    redirect_uri: `${BASE}/slack/oauth`,
    state: "install-1",
  });
  return `${SLACK}/oauth/v2/authorize?${q}`;
}

async function finishInstall(code, state) {
  if (state !== "install-1") throw new HttpError(400, "bad state");
  const res = await fetch(`${SLACK}/api/oauth.v2.access`, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({
      client_id: process.env.SLACK_CLIENT_ID, client_secret: process.env.SLACK_CLIENT_SECRET, code, redirect_uri: `${BASE}/slack/oauth`,
    }).toString(),
  });
  const out = await res.json();
  if (!out.ok) throw new HttpError(502, `oauth.v2.access: ${out.error}`);
  // The incoming webhook URL is kept with the install, as apps keep it.
  db.prepare("INSERT OR REPLACE INTO installs (team_id, bot_token, bot_user, channel_id, webhook_url) VALUES (?, ?, ?, ?, ?)").run(
    out.team.id, out.access_token, out.bot_user_id, out.incoming_webhook.channel_id, out.incoming_webhook.url);
  return { team: out.team.name, webhook_channel: out.incoming_webhook.channel };
}

// findChannel pages through conversations.list, two at a time, until it finds the channel.
async function findChannel(name) {
  let cursor = "";
  do {
    const page = await slack("conversations.list", { limit: 2, cursor, exclude_archived: true }, { form: true });
    const hit = page.channels.find((c) => c.name === name);
    if (hit) return hit;
    cursor = page.response_metadata.next_cursor;
  } while (cursor);
  throw new HttpError(404, `no channel ${name}`);
}

async function deploy({ service, version, by }) {
  const channel = await findChannel("deploys");
  if (!channel.is_member) await slack("conversations.join", { channel: channel.id }, { form: true });
  const posted = await slack("chat.postMessage", {
    channel: channel.id,
    text: `${service} ${version} is deploying`,
    blocks: [{ type: "section", text: { type: "mrkdwn", text: `*${service}* \`${version}\` is deploying` } }],
    username: "Deploy bot",
    icon_emoji: ":rocket:",
  });
  await slack("chat.postMessage", { channel: channel.id, thread_ts: posted.ts, text: `Started by ${by}` }, { form: true });
  const deployer = (await slack("users.lookupByEmail", { email: by }, { form: true })).user;
  await slack("chat.postEphemeral", { channel: channel.id, user: deployer.id, text: `Your deploy of ${service} started` }, { form: true });
  const changelog = `## ${service} ${version}\n- faster\n`;
  const upload = await slack("files.getUploadURLExternal", { filename: `${service}-${version}.md`, length: Buffer.byteLength(changelog) }, { form: true });
  const up = await fetch(upload.upload_url, { method: "POST", headers: { "Content-Type": "text/markdown" }, body: changelog });
  if (!up.ok) throw new HttpError(502, `upload: ${up.status}`);
  await slack("files.completeUploadExternal", {
    files: [{ id: upload.file_id, title: "Changelog" }], channel_id: channel.id, initial_comment: "Changelog", thread_ts: posted.ts,
  }, { form: true });
  await slack("chat.update", { channel: channel.id, ts: posted.ts, text: `${service} ${version} is live` });
  db.prepare("INSERT INTO deploys (service, version, channel, ts) VALUES (?, ?, ?, ?)").run(service, version, channel.id, posted.ts);
  await webhook(install().webhook_url, { text: `Deployed ${service} ${version}` }, false);
  await webhook(process.env.SLACK_ALERTS_WEBHOOK, { text: `Alert: ${service} restarted`, attachments: [{ color: "warning", text: "1 pod" }] }, true);
  return { channel: channel.id, ts: posted.ts };
}

async function rollback(id) {
  const row = db.prepare("SELECT * FROM deploys WHERE id = ?").get(Number(id));
  if (!row) throw new HttpError(404, "no such deploy");
  await slack("chat.delete", { channel: row.channel, ts: row.ts }, { form: true });
  const found = (await slack("users.lookupByEmail", { email: "ada@acme.test" }, { form: true })).user;
  const ada = (await slack("users.info", { user: found.id }, { form: true })).user;
  const dm = await slack("conversations.open", { users: ada.id }, { form: true });
  await slack("chat.postMessage", { channel: dm.channel.id, text: `${row.service} ${row.version} was rolled back` });
  return { rolled_back: row.version };
}

createServer(async (req, res) => {
  const chunks = [];
  for await (const c of req) chunks.push(c);
  const url = new URL(req.url, "http://app");
  const send = (status, value) => {
    res.writeHead(status, { "Content-Type": "application/json" });
    res.end(JSON.stringify(value));
  };
  try {
    if (url.pathname === "/health") return res.end("ok");
    if (url.pathname === "/slack/install") {
      res.writeHead(302, { Location: installLink() });
      return res.end();
    }
    if (url.pathname === "/slack/oauth") return send(200, await finishInstall(url.searchParams.get("code"), url.searchParams.get("state")));
    if (req.method === "POST" && url.pathname === "/deploys") return send(201, await deploy(JSON.parse(Buffer.concat(chunks).toString())));
    const m = url.pathname.match(/^\/deploys\/(\d+)\/rollback$/);
    if (req.method === "POST" && m) return send(200, await rollback(m[1]));
    send(404, { error: "not found" });
  } catch (err) {
    send(err.status ?? 500, { error: err.message });
  }
}).listen(Number(process.env.PORT));
