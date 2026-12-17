import { crc32, deflateSync } from "node:zlib";

// Calls Ghost's public HTTP interfaces (Admin, Content and Members APIs, public pages) for the seed
// and the scenarios. Only Node's fetch; nothing from Ghost's code.
export const base = process.env.APP_URL ?? process.env.DOPPEL_APP_URL;
// Ghost checks that a staff session's requests come from its admin origin, its configured url.
// Requests carry the origin of the address they go to, as a browser's would; with app.host,
// doppel's proxy presents it to Ghost as the configured url (docs/config.md).
export const origin = new URL(base).origin;

// Cookies by name: the staff session, and a member's session after signing in.
const jar = new Map();
const cookieHeader = () => [...jar].map(([k, v]) => `${k}=${v}`).join("; ");
export const clearCookies = () => jar.clear();

export async function request(method, path, { body, headers = {}, form, raw = false } = {}) {
  const init = { method, headers: { origin, ...headers }, redirect: "manual" };
  if (jar.size) init.headers.cookie = cookieHeader();
  if (form) {
    init.body = form;
  } else if (body !== undefined) {
    init.headers["content-type"] = "application/json";
    init.body = JSON.stringify(body);
  }
  const res = await fetch(base + path, init);
  const setCookie = res.headers.getSetCookie?.() ?? [];
  for (const c of setCookie) {
    const pair = c.split(";")[0];
    const eq = pair.indexOf("=");
    jar.set(pair.slice(0, eq), pair.slice(eq + 1));
  }
  if (raw) return res;
  const text = await res.text();
  if (res.status >= 400) throw new Error(`${method} ${path}: ${res.status} ${text.slice(0, 2000)}`);
  if (!text) return null;
  try {
    return JSON.parse(text);
  } catch {
    return text;
  }
}

// Waits until Ghost and doppel's fakes are idle, through doppel's wait endpoint, which never reaches
// Ghost and is never recorded. doppel already waits like this before each request it passes on;
// this is for reading what Ghost writes in the background without a request.
export async function idle() {
  const res = await fetch(base + "/_doppel/wait?timeout=60s");
  if (res.status !== 200) throw new Error(`Ghost was not idle: ${res.status} ${await res.text()}`);
}

export const admin = (method, path, body, opts = {}) => request(method, "/ghost/api/admin" + path, { body, ...opts });
export const members = (method, path, body, opts = {}) => request(method, "/members/api" + path, { body, ...opts });

export async function login(email = process.env.GHOST_OWNER_EMAIL, password = process.env.GHOST_OWNER_PASSWORD) {
  jar.clear();
  await admin("POST", "/session/", { username: email, password });
}

// Stripe's API, on doppel's fake, for what a customer does outside Ghost (a subscription made in
// Stripe, a cancellation in the customer portal). Any key works.
export async function stripe(method, path, params) {
  const body = params ? new URLSearchParams(params).toString() : undefined;
  const res = await fetch(process.env.DOPPEL_FAKE_STRIPE_URL + path, {
    method,
    headers: { authorization: `Bearer ${process.env.GHOST_STRIPE_SECRET_KEY}`, ...(body ? { "content-type": "application/x-www-form-urlencoded" } : {}) },
    body,
  });
  const json = await res.json();
  if (!res.ok) throw new Error(`stripe ${method} ${path}: ${res.status} ${JSON.stringify(json)}`);
  return json;
}

// Ghost emails invitation and sign-in links. doppel's mail fake keeps what was sent but offers no
// inbox to read it from during a run, so the token in the link is read from Ghost's database, as
// following the link would use it. Read-only; nothing is written.
async function db() {
  const { default: Database } = await import("better-sqlite3");
  return new Database(process.env.DOPPEL_SQLITE_PATH, { readonly: true, fileMustExist: true });
}
export async function inviteToken(email) {
  const conn = await db();
  try {
    return conn.prepare("select token from invites where email = ? order by created_at desc, id desc limit 1").get(email).token;
  } finally {
    conn.close();
  }
}
// The status of the newsletter email for a post. Read from the database rather than the Admin API:
// every API request makes Ghost draw a random request id, so polling the app a timing-dependent
// number of times would shift every random value it draws after, such as link-tracking codes.
export async function emailStatus(postId) {
  const conn = await db();
  try {
    return conn.prepare("select status, email_count from emails where post_id = ?").get(postId);
  } finally {
    conn.close();
  }
}
export async function magicLinkToken(email) {
  const conn = await db();
  try {
    return conn.prepare("select token from tokens where json_extract(data, '$.email') = ? order by created_at desc, id desc limit 1").get(email).token;
  } finally {
    conn.close();
  }
}

// A deterministic stream of words for content, independent of doppel's seeded Math.random, so that
// the seed's own choices don't shift when Ghost draws more or fewer random numbers.
let state = 0x9e3779b9;
export function rand() {
  state ^= state << 13;
  state ^= state >>> 17;
  state ^= state << 5;
  return (state >>> 0) / 4294967296;
}
const words = (
  "garden river lantern copper meadow harbor cedar velvet summit orchard ember quarry willow canyon " +
  "prism falcon market ledger signal compass harvest island marble thunder violet anchor beacon"
).split(" ");
export const pick = (list) => list[Math.floor(rand() * list.length)];
export const sentence = (n) => Array.from({ length: n }, () => pick(words)).join(" ");
export const title = (n) => sentence(n).replace(/(^|\s)\w/g, (s) => s.toUpperCase());

// A small valid PNG, solid colour, made here so the scenario needs no files.
export function png(w, h) {
  const chunk = (type, data) => {
    const len = Buffer.alloc(4); len.writeUInt32BE(data.length);
    const td = Buffer.concat([Buffer.from(type), data]);
    const crc = Buffer.alloc(4); crc.writeUInt32BE(crc32(td) >>> 0);
    return Buffer.concat([len, td, crc]);
  };
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(w, 0); ihdr.writeUInt32BE(h, 4); ihdr[8] = 8; ihdr[9] = 2;
  const raw = Buffer.alloc((w * 3 + 1) * h);
  for (let y = 0; y < h; y++) for (let x = 0; x < w; x++) raw.set([20 + x * 3, 90, 160 - y * 2], y * (w * 3 + 1) + 1 + x * 3);
  return Buffer.concat([Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]), chunk("IHDR", ihdr), chunk("IDAT", deflateSync(raw)), chunk("IEND", Buffer.alloc(0))]);
}

export async function upload(name, bytes, purpose = "image") {
  const form = new FormData();
  form.append("file", new Blob([bytes], { type: "image/png" }), name);
  form.append("purpose", purpose);
  form.append("ref", name);
  const { images: [image] } = await request("POST", "/ghost/api/admin/images/upload/", { form });
  return image.url;
}
