// Ghost scenarios, one per name: node doppel-scenario.mjs <name>. Each uses Ghost's public
// interfaces only: the Admin, Content and Members APIs and the public site.
import { admin, base, clearCookies, emailStatus, idle, login, magicLinkToken, members, png, request, upload } from "./doppel-lib.mjs";

const site = (path) => request("GET", path, { raw: true }).then(async (r) => ({ status: r.status, body: await r.text(), location: r.headers.get("location") }));

// Follows a link Ghost or a fake answered with, through the app's address, so the request is
// recorded and ordered like any other: absolute links name the site by its configured url, and
// doppel's proxy keeps relative redirects inside its private prefix.
const prefix = new URL(base).pathname.replace(/\/$/, "");
function appPath(link) {
  const u = new URL(link, process.env.GHOST_URL);
  const path = prefix && u.pathname.startsWith(prefix + "/") ? u.pathname.slice(prefix.length) : u.pathname;
  return path + u.search;
}

async function draft(title, extra = {}) {
  const { posts: [post] } = await admin("POST", "/posts/?source=html", {
    posts: [{ title, html: `<p>${title}: notes from the river market, written for the weekly round-up.</p>`, status: "draft", tags: [{ name: "Dispatches" }], ...extra }],
  });
  return post;
}

const scenarios = {
  // An editor publishes a post and sends it as a newsletter to every subscriber.
  async newsletter() {
    await login();
    const { newsletters } = await admin("GET", "/newsletters/?filter=status:active");
    const post = await draft("The river market reopens");
    const { posts: [sent] } = await admin("PUT", `/posts/${post.id}/?newsletter=${newsletters[0].slug}&email_segment=all`, {
      posts: [{ status: "published", updated_at: post.updated_at }],
    });
    // Ghost sends the newsletter, and the post.published webhook, in the background after
    // answering. The status below is read from the database, not through a request, so doppel
    // waits for Ghost to be idle only when asked.
    await idle();
    const email = await emailStatus(sent.id);
    if (email?.status !== "submitted") throw new Error(`newsletter: ${email?.status}`);
    console.log(JSON.stringify({ post: sent.slug, email: email.status, recipients: email.email_count }));
  },

  // A reader signs up from the site: Ghost emails a magic link, the reader follows it.
  async signup() {
    const email = "river.reader@readers.doppel.test";
    const integrityToken = await members("GET", "/integrity-token/");
    await members("POST", "/send-magic-link/", { email, emailType: "signup", name: "River Reader", integrityToken });
    const token = await magicLinkToken(email);
    const landing = await site(`/members/?token=${encodeURIComponent(token)}&action=signup`);
    if (landing.status !== 302) throw new Error(`magic link: ${landing.status}`);
    await site(appPath(landing.location));
    const member = await members("GET", "/member/");
    console.log(JSON.stringify({ member: member.email, status: member.status }));
  },

  // A signed-in member upgrades through Stripe Checkout; Stripe's webhooks make them paid.
  async checkout() {
    const email = "member001@readers.doppel.test";
    clearCookies();
    const integrityToken = await members("GET", "/integrity-token/");
    await members("POST", "/send-magic-link/", { email, emailType: "signin", integrityToken });
    const landing = await site(`/members/?token=${encodeURIComponent(await magicLinkToken(email))}&action=signin`);
    if (landing.status !== 302) throw new Error(`magic link: ${landing.status}`);
    const identity = await members("GET", "/session/");
    await login();
    const { tiers } = await admin("GET", "/tiers/?filter=type:paid%2Bactive:true&limit=all");
    const tier = tiers.find((t) => t.name === "Supporter");
    const session = await members("POST", "/create-stripe-checkout-session/", {
      identity, tierId: tier.id, cadence: "month", metadata: { checkoutType: "upgrade" },
    });
    const paid = await fetch(session.url, { redirect: "manual" });
    const back = await site(appPath(paid.headers.get("location")));
    const { members: [member] } = await admin("GET", `/members/?filter=email:'${email}'&include=tiers`);
    console.log(JSON.stringify({ back: back.status, status: member.status, tiers: member.tiers.map((t) => t.name) }));
  },

  // Publishing fires the custom integration's post.published webhook.
  async webhook() {
    await login();
    const post = await draft("Harbor lights, a photo essay");
    await admin("PUT", `/posts/${post.id}/`, { posts: [{ status: "published", updated_at: post.updated_at }] });
    const { integrations } = await admin("GET", "/integrations/?include=webhooks&filter=type:custom");
    const hooks = integrations.flatMap((i) => i.webhooks).map((w) => ({ event: w.event, status: w.last_triggered_status, error: w.last_triggered_error }));
    console.log(JSON.stringify({ hooks }));
  },

  // An author uploads a feature image and uses it on a post.
  async upload() {
    await login();
    const image = { url: await upload("harbor.png", png(640, 360)) };
    const post = await draft("Harbor at dawn", { feature_image: image.url });
    // Ghost only resizes dimensions declared by the active theme or imageOptimization config.
    // The shipped Source theme declares w320; w300 redirects to the original by design.
    const resized = await request("GET", appPath(image.url.replace("/content/images/", "/content/images/size/w320/")), { raw: true });
    const bytes = Buffer.from(await resized.arrayBuffer());
    if (resized.status !== 200 || bytes.length < 24 || bytes.subarray(1, 4).toString() !== "PNG") {
      throw new Error(`resize: ${resized.status} ${resized.headers.get("location")}`);
    }
    const width = bytes.readUInt32BE(16), height = bytes.readUInt32BE(20);
    if (width !== 320 || height !== 180) throw new Error(`resize: expected 320x180, got ${width}x${height}`);
    console.log(JSON.stringify({ image: image.url, post: post.slug, resized: { width, height } }));
  },

  // A reader browses: the home page, an archive, tags, authors, posts, RSS and the sitemap, and an
  // app reads the same through the Content API.
  async browse() {
    await login();
    const { integrations } = await admin("GET", "/integrations/?include=api_keys&limit=all");
    const key = integrations.find((i) => i.name === "Newsroom automations").api_keys.find((k) => k.type === "content").secret;
    clearCookies();
    const content = (path) => request("GET", `/ghost/api/content${path}${path.includes("?") ? "&" : "?"}key=${key}`);
    const { posts, meta } = await content("/posts/?limit=15&include=tags,authors&order=published_at%20desc,id%20desc");
    await content("/posts/?limit=5&filter=featured:true");
    const { tags } = await content("/tags/?limit=10&include=count.posts&order=name%20asc");
    const { authors } = await content("/authors/?limit=all&order=name%20asc");
    await content("/settings/");
    await content(`/posts/slug/${posts[0].slug}/?include=tags,authors`);
    await content(`/posts/?filter=tag:${tags[0].slug}&limit=10`);
    const pages = ["/", "/page/2/", "/page/3/", `/tag/${tags[0].slug}/`, `/author/${authors[0].slug}/`, "/rss/", "/sitemap.xml", "/sitemap-posts.xml"];
    for (const p of posts.slice(0, 8)) pages.push(`/${p.slug}/`);
    const statuses = [];
    for (const p of pages) statuses.push((await site(p)).status);
    console.log(JSON.stringify({ posts: meta.pagination.total, pages: pages.length, statuses }));
  },
};

const name = process.argv[2];
if (!scenarios[name]) throw new Error(`unknown scenario ${name} (${Object.keys(scenarios).join(", ")})`);
await scenarios[name]();
