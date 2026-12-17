// A signup form protected by a CAPTCHA, verified on the server with each provider's siteverify
// endpoint over fetch. CAPTCHA_BASE replaces the providers' origins (doppel's fake in a run).
import { createServer } from "node:http";
import { DatabaseSync } from "node:sqlite";

const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec("CREATE TABLE IF NOT EXISTS signups (id INTEGER PRIMARY KEY, email TEXT NOT NULL, provider TEXT NOT NULL)");

const base = (real) => process.env.CAPTCHA_BASE ?? real;
const ACTION = "signup";

// Each provider: where it verifies, how, and what a pass means.
const PROVIDERS = {
  turnstile: {
    url: () => base("https://challenges.cloudflare.com") + "/turnstile/v0/siteverify",
    // Turnstile takes JSON as well as a form; this app sends JSON.
    request: (token, ip) => ({
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ secret: process.env.TURNSTILE_SECRET, response: token, remoteip: ip }),
    }),
    passed: (r) => r.success && r.action === ACTION,
  },
  recaptcha: {
    url: () => base("https://www.google.com") + "/recaptcha/api/siteverify",
    request: (token, ip) => ({ body: new URLSearchParams({ secret: process.env.RECAPTCHA_SECRET, response: token, remoteip: ip }) }),
    passed: (r) => r.success && r.action === ACTION && r.score >= 0.5,
  },
  hcaptcha: {
    url: () => base("https://api.hcaptcha.com") + "/siteverify",
    request: (token) => ({ body: new URLSearchParams({ secret: process.env.HCAPTCHA_SECRET, response: token }) }),
    passed: (r) => r.success,
  },
};

async function verify(provider, token) {
  const p = PROVIDERS[provider];
  if (!p) return { ok: false, reason: ["no-such-provider"] };
  const res = await fetch(p.url(), { method: "POST", ...p.request(token, "203.0.113.7") });
  const out = await res.json();
  return { ok: res.ok && p.passed(out), reason: out["error-codes"] ?? [], score: out.score };
}

createServer((req, res) => {
  let raw = "";
  req.on("data", (c) => (raw += c));
  req.on("end", async () => {
    let status = 200, payload;
    try {
      if (req.method === "GET" && req.url === "/health") {
        payload = { ok: true };
      } else if (req.method === "POST" && req.url === "/signup") {
        const { email, provider, token } = JSON.parse(raw);
        const check = await verify(provider, token);
        if (!check.ok) {
          status = 403;
          payload = { error: "captcha failed", reason: check.reason, score: check.score };
        } else {
          const info = db.prepare("INSERT INTO signups (email, provider) VALUES (?, ?)").run(email, provider);
          status = 201;
          payload = { id: Number(info.lastInsertRowid) };
        }
      } else {
        status = 404;
        payload = { error: "not found" };
      }
    } catch (err) {
      status = 500;
      payload = { error: err.message };
    }
    res.writeHead(status, { "Content-Type": "application/json" });
    res.end(JSON.stringify(payload));
  });
}).listen(Number(process.env.PORT));
