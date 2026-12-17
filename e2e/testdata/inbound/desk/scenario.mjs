// Ada replies to the ticket email the seed sent: the scenario reads that email back from the
// provider's fake for its Message-ID and Reply-To, and asks the fake to deliver her reply, then
// a forged one. Each delivery answers only once the desk has.
const APP = process.env.APP_URL;
const FAKE = process.env.FAKE_URL;

async function json(res) {
  const text = await res.text();
  if (!res.ok) throw new Error(`${res.status} ${text}`);
  return JSON.parse(text);
}

const { emails } = await json(await fetch(`${FAKE}/_doppel/sent?to=ada@example.com`));
if (emails.length !== 1) throw new Error(`want one email to Ada, got ${JSON.stringify(emails)}`);
const sent = emails[0];

const reply = {
  from: "Ada Lovelace <ada@example.com>",
  to: sent.reply_to,
  subject: `Re: ${sent.subject}`,
  text: "Tuesday at 10 works.\n\nOn Monday Desk wrote:\n> We got your request",
  stripped_text: "Tuesday at 10 works.",
  in_reply_to: sent.message_id,
};
const good = await json(await fetch(`${FAKE}/_doppel/inbound`, { method: "POST", body: JSON.stringify(reply) }));
console.log("reply", JSON.stringify(good));
if (good.status !== 200) process.exit(1);

const forged = await json(await fetch(`${FAKE}/_doppel/inbound`, { method: "POST", body: JSON.stringify({ ...reply, from: "eve@example.com", bad_signature: true }) }));
console.log("forged", JSON.stringify(forged));
if (forged.status !== 401) process.exit(1);

console.log("ticket", JSON.stringify(await json(await fetch(`${APP}/tickets/1`))));
