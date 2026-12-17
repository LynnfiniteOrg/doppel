// "Sign in with GitHub" the way the common libraries do it, spoken with fetch: the web flow with
// PKCE, then /user, /user/emails, /user/orgs and /user/teams on GitHub Enterprise's /api/v3 base,
// into a user record and a session cookie.
import { createServer } from "node:http";
import { createHash, randomBytes } from "node:crypto";
import { openDb } from "./db.mjs";

const db = openDb();
const GITHUB = process.env.GITHUB_URL;
const API = process.env.GITHUB_API_URL;
const BASE = process.env.BASE_URL;
const CLIENT_ID = process.env.GITHUB_CLIENT_ID;
const CLIENT_SECRET = process.env.GITHUB_CLIENT_SECRET;
const SCOPE = "read:user user:email read:org";
const CALLBACK = `${BASE}/auth/github/callback`;

class HttpError extends Error {
  constructor(status, message) { super(message); this.status = status; }
}

async function github(path, token) {
  const res = await fetch(API + path, {
    headers: { Authorization: `Bearer ${token}`, Accept: "application/vnd.github+json", "X-GitHub-Api-Version": "2022-11-28" },
  });
  if (!res.ok) throw new HttpError(502, `GitHub ${path}: ${res.status} ${await res.text()}`);
  return res.json();
}

function login(url) {
  const state = randomBytes(16).toString("hex");
  const verifier = randomBytes(32).toString("base64url");
  db.prepare("INSERT INTO logins (state, verifier) VALUES (?, ?)").run(state, verifier);
  const q = new URLSearchParams({
    client_id: CLIENT_ID, redirect_uri: CALLBACK, scope: SCOPE, state,
    code_challenge: createHash("sha256").update(verifier).digest("base64url"), code_challenge_method: "S256",
  });
  if (url.searchParams.get("as")) q.set("login", url.searchParams.get("as"));
  return `${GITHUB}/login/oauth/authorize?${q}`;
}

async function callback(url) {
  const state = url.searchParams.get("state");
  const row = db.prepare("SELECT verifier FROM logins WHERE state = ?").get(state);
  if (!row) throw new HttpError(400, "unknown state");
  db.prepare("DELETE FROM logins WHERE state = ?").run(state);
  if (url.searchParams.get("error")) throw new HttpError(401, `sign-in failed: ${url.searchParams.get("error")}`);
  const res = await fetch(`${GITHUB}/login/oauth/access_token`, {
    method: "POST",
    headers: { Accept: "application/json", "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({
      client_id: CLIENT_ID, client_secret: CLIENT_SECRET, code: url.searchParams.get("code"),
      redirect_uri: CALLBACK, code_verifier: row.verifier,
    }),
  });
  const token = await res.json();
  if (token.error) throw new HttpError(502, `token: ${token.error}`);
  const profile = await github("/user", token.access_token);
  const emails = await github("/user/emails", token.access_token);
  const orgs = await github("/user/orgs", token.access_token);
  const teams = await github("/user/teams", token.access_token);
  const email = profile.email ?? emails.find((e) => e.primary && e.verified)?.email ?? null;
  const user = {
    github_id: profile.id, login: profile.login, name: profile.name ?? profile.login, email,
    orgs: orgs.map((o) => o.login).join(","), teams: teams.map((t) => `${t.organization.login}/${t.slug}`).join(","),
    profile_url: profile.html_url,
  };
  db.prepare(`INSERT INTO users (github_id, login, name, email, orgs, teams, profile_url) VALUES (?, ?, ?, ?, ?, ?, ?)
    ON CONFLICT(github_id) DO UPDATE SET login = excluded.login, name = excluded.name, email = excluded.email,
    orgs = excluded.orgs, teams = excluded.teams, profile_url = excluded.profile_url`)
    .run(user.github_id, user.login, user.name, user.email, user.orgs, user.teams, user.profile_url);
  const { id } = db.prepare("SELECT id FROM users WHERE github_id = ?").get(user.github_id);
  const sid = randomBytes(18).toString("base64url");
  db.prepare("INSERT INTO sessions (id, user_id, access_token, scope) VALUES (?, ?, ?, ?)").run(sid, id, token.access_token, token.scope);
  return { sid, user: { id, ...user } };
}

// sync refreshes every signed-in user's profile with the access token their session stored, as a
// background job would. Sessions the seed started are among them.
async function sync() {
  const out = [];
  for (const s of db.prepare("SELECT * FROM sessions ORDER BY rowid").all()) {
    const profile = await github("/user", s.access_token);
    db.prepare("UPDATE users SET login = ?, profile_url = ? WHERE id = ?").run(profile.login, profile.html_url, s.user_id);
    out.push({ login: profile.login, profile_url: profile.html_url, scope: s.scope });
  }
  return out;
}

function session(req) {
  const sid = /(?:^|;\s*)sid=([^;]+)/.exec(req.headers.cookie ?? "")?.[1];
  const row = sid && db.prepare("SELECT * FROM sessions WHERE id = ?").get(sid);
  if (!row) throw new HttpError(401, "not signed in");
  return row;
}

createServer(async (req, res) => {
  const url = new URL(req.url, "http://app");
  const send = (status, body, headers = {}) => {
    res.writeHead(status, { "Content-Type": "application/json", ...headers });
    res.end(JSON.stringify(body));
  };
  try {
    if (url.pathname === "/health") return send(200, { ok: true });
    if (req.method === "GET" && url.pathname === "/login") {
      res.writeHead(302, { Location: login(url) });
      return res.end();
    }
    if (req.method === "GET" && url.pathname === "/auth/github/callback") {
      const { sid, user } = await callback(url);
      return send(200, user, { "Set-Cookie": `sid=${sid}; HttpOnly; Path=/` });
    }
    if (req.method === "POST" && url.pathname === "/admin/sync") return send(200, await sync());
    if (req.method === "GET" && url.pathname === "/me") {
      const s = session(req);
      return send(200, db.prepare("SELECT * FROM users WHERE id = ?").get(s.user_id));
    }
    if (req.method === "POST" && url.pathname === "/logout") {
      db.prepare("DELETE FROM sessions WHERE id = ?").run(session(req).id);
      return send(200, { ok: true }, { "Set-Cookie": "sid=; Max-Age=0; Path=/" });
    }
    send(404, { error: "not found" });
  } catch (err) {
    send(err.status ?? 500, { error: err.message });
  }
}).listen(Number(process.env.PORT));
