// Seeds a realistic Ghost site through its Admin API: staff, tags, posts, paid tiers connected to
// Stripe, newsletters, members (free, complimentary and paying through Stripe) and a custom
// integration with outgoing webhooks.
import { admin, inviteToken, login, pick, png, rand, sentence, stripe, title, upload } from "./doppel-lib.mjs";

const counts = { staff: 0, tags: 0, posts: 0, members: 0, paid: 0, comped: 0 };

// The owner, then the site's settings. Stripe's keys were stored before Ghost booted
// (doppel-setup.mjs); any key works with the fake.
await admin("POST", "/authentication/setup/", {
  setup: [{ name: "Olive Owner", email: process.env.GHOST_OWNER_EMAIL, password: process.env.GHOST_OWNER_PASSWORD, blogTitle: "The Doppel Gazette" }],
});
await login();
// A cover of the site's own: without one Ghost renders its default cover image on
// static.ghost.org and fetches it over HTTP to put its size in each page's metadata. Its default
// favicon is on the site's own url, which Ghost reaches through app.host, so it stays.
const cover = await upload("cover.png", png(240, 120));
await admin("PUT", "/settings/", {
  settings: [
    { key: "cover_image", value: cover },
    { key: "description", value: "Field notes on rivers, markets and the people who keep them running." },
    { key: "members_signup_access", value: "all" },
    // Newsletters go through Mailgun. Ghost sends nothing until all three are set; the base URL is
    // Mailgun's own US region, as Ghost's settings store it, which doppel routes to the run's fake.
    { key: "mailgun_api_key", value: "key-doppelghost" },
    { key: "mailgun_domain", value: "mg.ghost.doppel.test" },
    { key: "mailgun_base_url", value: "https://api.mailgun.net/v3" },
  ],
});

// Staff: one of each role, invited by email and accepted with the invitation's token.
const { roles } = await admin("GET", "/roles/?permissions=assign");
const staff = [];
for (const [i, role] of ["Administrator", "Editor", "Author", "Contributor"].entries()) {
  const email = `${role.toLowerCase()}@ghost.doppel.test`;
  const name = `${title(1)} ${["Hart", "Okafor", "Lindqvist", "Moreau"][i]}`;
  await admin("POST", "/invites/", { invites: [{ email, role_id: roles.find((r) => r.name === role).id }] });
  await admin("POST", "/authentication/invitation/", {
    invitation: [{ token: await inviteToken(email), email, name, password: `Staff-${role}-7731` }],
  });
  counts.staff++;
}
await login();
const { users } = await admin("GET", "/users/?limit=all");
const writers = users.filter((u) => u.email !== "contributor@ghost.doppel.test");

// Tags and posts. Posts link only to the site itself: an external link makes Ghost send
// Webmentions to that site when the post is published.
const tags = Array.from({ length: 25 }, (_, i) => `${title(1)} ${i + 1}`);
counts.tags = tags.length;
for (let i = 0; i < 300; i++) {
  const html = Array.from({ length: 4 + Math.floor(rand() * 4) }, (_, p) =>
    p === 1 ? `<h2>${title(3)}</h2>` : `<p>${sentence(40 + Math.floor(rand() * 40))}.</p>`,
  ).join("") + `<p>More in <a href="${process.env.GHOST_URL}/tag/${encodeURIComponent(tags[i % tags.length].toLowerCase().replace(/ /g, "-"))}/">the archive</a>.</p>`;
  const visibility = i % 10 === 0 ? "paid" : i % 4 === 0 ? "members" : "public";
  await admin("POST", "/posts/?source=html", {
    posts: [{
      title: `${title(4)} ${i + 1}`,
      html,
      status: i % 20 === 19 ? "draft" : "published",
      featured: i % 25 === 0,
      visibility,
      custom_excerpt: sentence(18),
      tags: [{ name: tags[i % tags.length] }, { name: pick(tags) }],
      authors: [{ id: pick(writers).id }],
    }],
  });
  counts.posts++;
}

// Paid tiers. Saving prices on a tier makes Ghost create the Stripe product and prices.
const { tiers } = await admin("GET", "/tiers/?filter=type:paid");
const supporter = tiers[0];
await admin("PUT", `/tiers/${supporter.id}/`, {
  tiers: [{ ...supporter, name: "Supporter", description: "Every post, every week.", monthly_price: 600, yearly_price: 6000, currency: "usd", visibility: "public", benefits: ["Members-only posts", "The weekly digest"] }],
});
const { tiers: [patron] } = await admin("POST", "/tiers/", {
  tiers: [{ name: "Patron", description: "Support the newsroom.", monthly_price: 2000, yearly_price: 20000, currency: "usd", visibility: "public", benefits: ["Everything in Supporter", "Annual print edition"] }],
});

// Newsletters: the default one, renamed, and a weekly digest.
const { newsletters } = await admin("GET", "/newsletters/");
await admin("PUT", `/newsletters/${newsletters[0].id}/`, { newsletters: [{ name: "The Doppel Gazette", sender_reply_to: "newsletter" }] });
const { newsletters: [digest] } = await admin("POST", "/newsletters/", { newsletters: [{ name: "Weekly Digest", description: "The week's posts on Sunday.", subscribe_on_signup: false }] });

// Members: free, complimentary (a tier given by staff) and paying (a Stripe customer with a
// subscription, linked to the member by its Stripe customer id, as an import does).
// Ghost creates the tier's Stripe product and prices in the background; find the monthly price.
let monthly;
for (let tries = 0; !monthly && tries < 50; tries++) {
  const prices = await stripe("GET", "/v1/prices?active=true&limit=100");
  monthly = prices.data.find((p) => p.unit_amount === 600 && p.recurring?.interval === "month");
  if (!monthly) await new Promise((r) => setTimeout(r, 100));
}
if (!monthly) throw new Error("Ghost did not create the Supporter tier's Stripe price");
// How many paying members: each link costs Ghost's Stripe rate limiter 5 calls. Under a fixed clock
// the limiter never refills, and 2 was the most a seed could make; the stepping clock refills it with each
// request. One member in 25 is paying, so at most 16.
const paid = Number(process.env.GHOST_SEED_PAID ?? 0);
const labels = ["early-bird", "podcast", "events", "student"];
for (let i = 0; i < 400; i++) {
  const email = `member${String(i + 1).padStart(3, "0")}@readers.doppel.test`;
  const name = `${title(1)} ${title(1)}`;
  const member = { email, name, labels: i % 7 === 0 ? [{ name: pick(labels) }] : [] };
  if (i % 3 === 0) member.newsletters = [{ id: newsletters[0].id }, { id: digest.id }];
  if (i % 16 === 5) {
    member.tiers = [{ id: patron.id }];
    counts.comped++;
  }
  if (counts.paid < paid && i % 25 === 3) {
    const customer = await stripe("POST", "/v1/customers", { email, name });
    await stripe("POST", "/v1/subscriptions", { customer: customer.id, "items[0][price]": monthly.id, default_payment_method: "pm_card_visa" });
    member.stripe_customer_id = customer.id;
    counts.paid++;
  }
  await admin("POST", "/members/?send_email=false", { members: [member] });
  counts.members++;
}

// Slack, last: Ghost posts each published post to an incoming webhook, after answering the publish
// request. Connected while the seed publishes, those notifications' random draws (a request id, and
// their queries' ids) would interleave with the next request's at timing-dependent points.
await admin("PUT", "/settings/", {
  settings: [
    { key: "slack_url", value: process.env.DOPPEL_FAKE_SLACK_WEBHOOK_URL },
    { key: "slack_username", value: "Gazette" },
  ],
});

// A custom integration, as a site connects Zapier or its own automation, with outgoing webhooks.
const hook = process.env.GHOST_WEBHOOK_TARGET;
await admin("POST", "/integrations/?include=api_keys,webhooks", {
  integrations: [{
    name: "Newsroom automations",
    webhooks: [
      { event: "post.published", target_url: `${hook}/post-published`, secret: "doppel-webhook-secret" },
      { event: "member.added", target_url: `${hook}/member-added`, secret: "doppel-webhook-secret" },
    ],
  }],
});

console.log(JSON.stringify(counts));
