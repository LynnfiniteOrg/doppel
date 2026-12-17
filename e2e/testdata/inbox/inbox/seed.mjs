import assert from "node:assert/strict";

const APP = process.env.DOPPEL_APP_URL;

const sendRes = await fetch(`${APP}/magic-link`, {
  method: "POST",
  headers: { "Content-Type": "application/json" },
  body: JSON.stringify({ email: "seed@example.com" }),
});
assert.equal(sendRes.status, 200);

const inboxRes = await fetch(`${APP}/_doppel/inbox?kind=email&to=seed@example.com`);
assert.equal(inboxRes.status, 200);
const inbox = await inboxRes.json();
assert.equal(inbox.items.length, 1);

const match = /token=([0-9a-f]+)/.exec(inbox.items[0].item.text);
assert(match, `expected magic-link token in ${JSON.stringify(inbox.items[0])}`);

const verifyRes = await fetch(`${APP}/verify`, {
  method: "POST",
  headers: { "Content-Type": "application/json" },
  body: JSON.stringify({ token: match[1] }),
});
assert.equal(verifyRes.status, 200);
const verified = await verifyRes.json();
assert.equal(verified.email, "seed@example.com");
assert.equal(verified.verified, true);
