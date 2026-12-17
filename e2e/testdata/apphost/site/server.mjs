// A small site that must be configured with its own public URL, as Ghost is: it refuses requests
// whose Host isn't that URL's, refuses state-changing requests from another Origin, stores the URL
// in its settings, redirects absolutely, sets its session cookie for its own domain, and calls
// itself at that URL (its favicon and its API, by fetch, by node:http, and by a Go client that
// honors HTTP_PROXY when GO_CLIENT names one).
import http, { createServer } from "node:http";
import { execFile } from "node:child_process";
import { promisify } from "node:util";
import { openDb } from "./common.mjs";

const SITE = new URL(process.env.SITE_URL);
const runClient = promisify(execFile);
const FAVICON = "ICO";
const db = openDb();
const setting = (key) => db.prepare("SELECT value FROM settings WHERE key = ?").get(key)?.value;

function getText(url) {
  return new Promise((resolve, reject) => {
    http.get(url, (res) => {
      let b = "";
      res.on("data", (d) => (b += d));
      res.on("end", () => resolve(b));
    }).on("error", reject);
  });
}

async function handle(req, body) {
  if (req.headers.host !== SITE.host) return [421, { error: `this site is ${SITE.host}, not ${req.headers.host}` }];
  if (req.method !== "GET" && req.headers.origin && req.headers.origin !== SITE.origin) {
    return [403, { error: `origin ${req.headers.origin} is not ${SITE.origin}` }];
  }
  const url = new URL(req.url, SITE);
  if (req.method === "GET" && url.pathname === "/health") return [200, { ok: true }];
  if (req.method === "GET" && url.pathname === "/favicon.ico") return [200, FAVICON, { "Content-Type": "image/x-icon" }];
  if (url.pathname === "/api/site") return [200, { url: setting("url"), title: setting("title") }];
  if (req.method === "POST" && url.pathname === "/setup") {
    const { title } = JSON.parse(body);
    db.prepare("INSERT OR REPLACE INTO settings (key, value) VALUES ('url', ?), ('title', ?)").run(SITE.href.replace(/\/$/, ""), title);
    return [200, { url: setting("url"), title }];
  }
  if (req.method === "POST" && url.pathname === "/login") {
    // A staff session must come from the site's own origin.
    if (req.headers.origin !== SITE.origin) return [403, { error: "staff sessions need the site's origin" }];
    const { lastInsertRowid } = db.prepare("INSERT INTO sessions (name) VALUES (?)").run(JSON.parse(body).name);
    return [302, { ok: true }, {
      Location: new URL("/dashboard", SITE).href,
      "Set-Cookie": `sid=${lastInsertRowid}; Domain=${SITE.hostname}; Path=/; HttpOnly`,
    }];
  }
  if (req.method === "GET" && url.pathname === "/dashboard") {
    const sid = /(?:^|;\s*)sid=(\d+)/.exec(req.headers.cookie ?? "")?.[1];
    if (!sid) return [401, { error: "no session" }];
    const favicon = await (await fetch(new URL("/favicon.ico", SITE))).text();
    const site = await (await fetch(new URL("/api/site", SITE))).json();
    const viaHttp = JSON.parse(await getText(new URL("/api/site", SITE).href)).title;
    let goStatus = null;
    if (process.env.GO_CLIENT) {
      const { stdout } = await runClient(process.env.GO_CLIENT, [new URL("/api/site", SITE).href, "{}"], { encoding: "utf8", timeout: 10000 });
      goStatus = Number(stdout.split("\n")[0]);
    }
    db.prepare("INSERT INTO visits (session_id, favicon, title, via_http, go_status) VALUES (?, ?, ?, ?, ?)")
      .run(Number(sid), favicon, site.title, viaHttp, goStatus);
    return [200, { site, favicon, via_http: viaHttp, go_status: goStatus, post: new URL("/posts/1", SITE).href },
      { Link: `<${new URL("/style.css", SITE).href}>; rel=preload` }];
  }
  return [404, { error: "not found" }];
}

createServer((req, res) => {
  let body = "";
  req.on("data", (d) => (body += d));
  req.on("end", async () => {
    try {
      const [status, out, headers] = await handle(req, body);
      res.writeHead(status, { "Content-Type": "application/json", ...headers });
      res.end(typeof out === "string" ? out : JSON.stringify(out));
    } catch (e) {
      res.writeHead(500, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ error: String(e?.cause ?? e) }));
    }
  });
}).listen(Number(process.env.PORT), "127.0.0.1");
