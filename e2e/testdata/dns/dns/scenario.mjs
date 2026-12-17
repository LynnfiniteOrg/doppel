import assert from "node:assert/strict";

const APP = process.env.APP_URL;

const res = await fetch(`${APP}/dispatch`, { method: "POST" });
assert.equal(res.status, 200);
const data = await res.json();

assert.equal(data.hook.status, 200);
assert.equal(data.slack.status, 200);
assert.equal(data.self.status, 200);
assert(data.hook.ip.startsWith("198.51.100."));
assert(data.slack.ip.startsWith("198.51.100."));
assert(data.self.ip.startsWith("198.51.100."));
assert.equal(JSON.parse(data.self.body).pong, true);

const inboxRes = await fetch(`${APP}/_doppel/inbox`);
assert.equal(inboxRes.status, 200);
const inbox = await inboxRes.json();
assert(inbox.items.some((e) => e.kind === "webhook" && e.item.event === "ssrf.ok"));
assert(inbox.items.some((e) => e.kind === "slack" && e.item.channel === "#ops"));

console.log(JSON.stringify({ ok: true, ips: { hook: data.hook.ip, slack: data.slack.ip, self: data.self.ip } }));
