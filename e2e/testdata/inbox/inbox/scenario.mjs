import assert from "node:assert/strict";

const APP = process.env.APP_URL;

async function postJSON(path, body) {
  const res = await fetch(`${APP}${path}`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  return { status: res.status, body: await res.json() };
}

const m1 = await postJSON("/magic-link", { email: "alice@example.com" });
assert.equal(m1.status, 200);

const waitEmailRes = await fetch(`${APP}/_doppel/wait?for=email&to=alice@example.com&timeout=10s`);
assert.equal(waitEmailRes.status, 200);
const waitEmail = await waitEmailRes.json();
assert.equal(waitEmail.matched, true);
assert.equal(waitEmail.items.length, 1);

const tok1 = /token=([0-9a-f]+)/.exec(waitEmail.items[0].item.text)?.[1];
assert(tok1);
const v1 = await postJSON("/verify", { token: tok1 });
assert.equal(v1.status, 200);
assert.equal(v1.body.verified, true);

const m2 = await postJSON("/magic-link", { email: "alice@example.com" });
assert.equal(m2.status, 200);
const afterEmailRes = await fetch(`${APP}/_doppel/inbox?kind=email&to=alice@example.com&after=${waitEmail.items[0].index}`);
assert.equal(afterEmailRes.status, 200);
const afterEmail = await afterEmailRes.json();
assert.equal(afterEmail.items.length, 1);
assert(afterEmail.items[0].index > waitEmail.items[0].index);

const otpRes = await postJSON("/send-otp", { to: "+15550001111" });
assert.equal(otpRes.status, 200);
const smsRes = await fetch(`${APP}/_doppel/inbox?kind=sms&to=${encodeURIComponent("+15550001111")}`);
assert.equal(smsRes.status, 200);
const sms = await smsRes.json();
assert.equal(sms.items.length, 1);
assert.match(sms.items[0].item.Body, /Your OTP is \d{6}/);

const delayed = await postJSON("/delayed-notify", {});
assert.equal(delayed.status, 202);

const waitHook = await fetch(`${APP}/_doppel/wait?for=webhook&event=order.done&timeout=10s`);
assert.equal(waitHook.status, 200);
const hookBody = await waitHook.json();
assert.equal(hookBody.matched, true);
assert.equal(hookBody.items.length, 1);

const waitSlack = await fetch(`${APP}/_doppel/wait?for=slack&channel=ops&timeout=10s`);
assert.equal(waitSlack.status, 200);
const slackBody = await waitSlack.json();
assert.equal(slackBody.matched, true);
assert.equal(slackBody.items.length, 1);

const sql = encodeURIComponent("SELECT COUNT(*) FROM jobs WHERE status = 'done'");
const waitSQL = await fetch(`${APP}/_doppel/wait?for=${sql}&timeout=10s`);
assert.equal(waitSQL.status, 200);
const sqlBody = await waitSQL.json();
assert.equal(sqlBody.matched, true);

const badInbox = await fetch(`${APP}/_doppel/inbox?kind=bogus`);
assert.equal(badInbox.status, 400);
const badSQL = await fetch(`${APP}/_doppel/wait?for=${encodeURIComponent("DELETE FROM jobs")}`);
assert.equal(badSQL.status, 400);

console.log(JSON.stringify({
  ok: true,
  emailToken: tok1,
  secondEmailIndex: afterEmail.items[0].index,
  otpText: sms.items[0].item.Body,
  webhookEvent: hookBody.items[0].item.event,
  slackChannel: slackBody.items[0].item.channel,
}));
