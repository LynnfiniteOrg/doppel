// OpenID Connect sign-in the way the common libraries do it, spoken with fetch and node:crypto:
// discovery, the code flow with PKCE, state and nonce, the ID token checked against the JWKS,
// userinfo, refresh, revocation and RP-initiated logout, into a user record and a session. The
// database keeps the issuer and the ID token, which only reads the same in every fork because the
// fake's issuer is its stable address.
import { createServer } from "node:http";
import { createHash, createPublicKey, randomBytes, verify } from "node:crypto";
import { openDb } from "./db.mjs";

const db = openDb();
const ISSUER = process.env.OIDC_ISSUER;
const DISCOVERY = process.env.OIDC_DISCOVERY_URL;
const CLIENT_ID = process.env.OIDC_CLIENT_ID;
const CLIENT_SECRET = process.env.OIDC_CLIENT_SECRET;
const BASE = process.env.BASE_URL;
const SCOPE = "openid profile email offline_access";
const CALLBACK = `${BASE}/callback`;

class HttpError extends Error {
  constructor(status, message) { super(message); this.status = status; }
}

let provider;
async function discover() {
  if (provider) return provider;
  const meta = await (await fetch(DISCOVERY)).json();
  if (meta.issuer !== ISSUER) throw new HttpError(500, `issuer ${meta.issuer} is not ${ISSUER}`);
  const { keys } = await (await fetch(meta.jwks_uri)).json();
  provider = { meta, keys };
  return provider;
}

// client_secret_basic: id and secret form-encoded, then base64 (RFC 6749 2.3.1).
const basic = () => "Basic " + Buffer.from(`${encodeURIComponent(CLIENT_ID)}:${encodeURIComponent(CLIENT_SECRET)}`).toString("base64");

async function tokenRequest(params) {
  const { meta } = await discover();
  const res = await fetch(meta.token_endpoint, {
    method: "POST",
    headers: { Authorization: basic(), "Content-Type": "application/x-www-form-urlencoded", Accept: "application/json" },
    body: new URLSearchParams(params),
  });
  const body = await res.json();
  if (!res.ok) throw new HttpError(502, `token: ${body.error}: ${body.error_description}`);
  return body;
}

async function checkIdToken(token, nonce) {
  const { keys } = await discover();
  const [h, p, s] = token.split(".");
  const header = JSON.parse(Buffer.from(h, "base64url"));
  const jwk = keys.find((k) => k.kid === header.kid);
  if (header.alg !== "RS256" || !jwk) throw new HttpError(502, "unknown signing key");
  if (!verify("RSA-SHA256", Buffer.from(`${h}.${p}`), createPublicKey({ key: jwk, format: "jwk" }), Buffer.from(s, "base64url"))) {
    throw new HttpError(502, "bad ID token signature");
  }
  const claims = JSON.parse(Buffer.from(p, "base64url"));
  const now = Math.floor(Date.now() / 1000);
  if (claims.iss !== ISSUER || claims.aud !== CLIENT_ID || claims.exp <= now || (nonce && claims.nonce !== nonce)) {
    throw new HttpError(502, `bad ID token claims ${JSON.stringify(claims)}`);
  }
  return claims;
}

async function userinfo(accessToken) {
  const { meta } = await discover();
  const res = await fetch(meta.userinfo_endpoint, { headers: { Authorization: `Bearer ${accessToken}` } });
  if (!res.ok) throw new HttpError(502, `userinfo: ${res.status}`);
  return res.json();
}

async function login(url) {
  const { meta } = await discover();
  const state = randomBytes(16).toString("hex");
  const nonce = randomBytes(16).toString("hex");
  const verifier = randomBytes(32).toString("base64url");
  db.prepare("INSERT INTO logins (state, nonce, verifier) VALUES (?, ?, ?)").run(state, nonce, verifier);
  const q = new URLSearchParams({
    response_type: "code", client_id: CLIENT_ID, redirect_uri: CALLBACK, scope: SCOPE, state, nonce,
    code_challenge: createHash("sha256").update(verifier).digest("base64url"), code_challenge_method: "S256",
  });
  if (url.searchParams.get("hint")) q.set("login_hint", url.searchParams.get("hint"));
  if (url.searchParams.get("mode")) q.set("response_mode", url.searchParams.get("mode"));
  return `${meta.authorization_endpoint}?${q}`;
}

async function callback(params) {
  const state = params.get("state");
  const row = db.prepare("SELECT * FROM logins WHERE state = ?").get(state);
  if (!row) throw new HttpError(400, "unknown state");
  db.prepare("DELETE FROM logins WHERE state = ?").run(state);
  if (params.get("error")) throw new HttpError(401, `sign-in failed: ${params.get("error")}`);
  const tokens = await tokenRequest({
    grant_type: "authorization_code", code: params.get("code"), redirect_uri: CALLBACK, code_verifier: row.verifier,
  });
  const claims = await checkIdToken(tokens.id_token, row.nonce);
  const info = await userinfo(tokens.access_token);
  if (info.sub !== claims.sub) throw new HttpError(502, "userinfo is for someone else");
  db.prepare(`INSERT INTO users (iss, sub, email, name, groups_) VALUES (?, ?, ?, ?, ?)
    ON CONFLICT(iss, sub) DO UPDATE SET email = excluded.email, name = excluded.name, groups_ = excluded.groups_`)
    .run(claims.iss, info.sub, info.email ?? null, info.name ?? null, (info.groups ?? []).join(","));
  const user = db.prepare("SELECT * FROM users WHERE iss = ? AND sub = ?").get(claims.iss, info.sub);
  const sid = randomBytes(18).toString("base64url");
  db.prepare("INSERT INTO sessions (id, user_id, access_token, refresh_token, id_token, scope, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?)")
    .run(sid, user.id, tokens.access_token, tokens.refresh_token, tokens.id_token, tokens.scope, Math.floor(Date.now() / 1000) + tokens.expires_in);
  return { sid, user };
}

function session(req) {
  const sid = /(?:^|;\s*)sid=([^;]+)/.exec(req.headers.cookie ?? "")?.[1];
  const row = sid && db.prepare("SELECT * FROM sessions WHERE id = ?").get(sid);
  if (!row) throw new HttpError(401, "not signed in");
  return row;
}

async function refresh(s) {
  const tokens = await tokenRequest({ grant_type: "refresh_token", refresh_token: s.refresh_token });
  await checkIdToken(tokens.id_token);
  db.prepare("UPDATE sessions SET access_token = ?, refresh_token = ?, id_token = ? WHERE id = ?")
    .run(tokens.access_token, tokens.refresh_token ?? s.refresh_token, tokens.id_token, s.id);
  return { access_token: tokens.access_token, userinfo: await userinfo(tokens.access_token) };
}

async function logout(s) {
  const { meta } = await discover();
  const res = await fetch(meta.revocation_endpoint, {
    method: "POST", headers: { Authorization: basic(), "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({ token: s.refresh_token, token_type_hint: "refresh_token" }),
  });
  if (!res.ok) throw new HttpError(502, `revoke: ${res.status}`);
  db.prepare("DELETE FROM sessions WHERE id = ?").run(s.id);
  const q = new URLSearchParams({ id_token_hint: s.id_token, post_logout_redirect_uri: `${BASE}/logged-out`, state: "bye" });
  return `${meta.end_session_endpoint}?${q}`;
}

// revalidate checks every stored session against the provider, as a nightly job would: the stored
// ID token still verifies for the configured issuer, and its refresh token still works. Sessions
// the seed started are among them.
async function revalidate() {
  const out = [];
  for (const s of db.prepare("SELECT * FROM sessions ORDER BY rowid").all()) {
    const claims = await checkIdToken(s.id_token);
    const { access_token, userinfo: info } = await refresh(s);
    out.push({ iss: claims.iss, sub: claims.sub, email: info.email, access_token });
  }
  return out;
}

function readBody(req) {
  return new Promise((resolve) => {
    let b = "";
    req.on("data", (c) => (b += c));
    req.on("end", () => resolve(b));
  });
}

createServer(async (req, res) => {
  const url = new URL(req.url, "http://app");
  const send = (status, body, headers = {}) => {
    res.writeHead(status, { "Content-Type": "application/json", ...headers });
    res.end(JSON.stringify(body));
  };
  const redirect = (to, headers = {}) => {
    res.writeHead(302, { Location: to, ...headers });
    res.end();
  };
  try {
    if (url.pathname === "/health") return send(200, { ok: true });
    if (req.method === "GET" && url.pathname === "/login") return redirect(await login(url));
    if (url.pathname === "/callback") {
      const params = req.method === "POST" ? new URLSearchParams(await readBody(req)) : url.searchParams;
      const { sid, user } = await callback(params);
      return send(200, user, { "Set-Cookie": `sid=${sid}; HttpOnly; Path=/` });
    }
    if (req.method === "GET" && url.pathname === "/me") {
      const s = session(req);
      return send(200, db.prepare("SELECT * FROM users WHERE id = ?").get(s.user_id));
    }
    if (req.method === "GET" && url.pathname === "/session") {
      const s = session(req);
      const claims = JSON.parse(Buffer.from(s.id_token.split(".")[1], "base64url"));
      return send(200, { id_token: s.id_token, iss: claims.iss, sub: claims.sub, scope: s.scope });
    }
    if (req.method === "POST" && url.pathname === "/refresh") return send(200, await refresh(session(req)));
    if (req.method === "POST" && url.pathname === "/admin/revalidate") return send(200, await revalidate());
    if (req.method === "POST" && url.pathname === "/logout") return redirect(await logout(session(req)), { "Set-Cookie": "sid=; Max-Age=0; Path=/" });
    if (req.method === "GET" && url.pathname === "/logged-out") return send(200, { signed_out: true, state: url.searchParams.get("state") });
    send(404, { error: "not found" });
  } catch (err) {
    send(err.status ?? 500, { error: err.message });
  }
}).listen(Number(process.env.PORT));
