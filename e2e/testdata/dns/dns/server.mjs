import assert from "node:assert/strict";
import dns from "node:dns";
import dnsPromises from "node:dns/promises";
import http from "node:http";
import https from "node:https";
import util from "node:util";

const lookupAsync = util.promisify(dns.lookup);

function assertSafeIP(ip) {
  const parts = ip.split(".").map(Number);
  if (parts.length !== 4 || parts.some(Number.isNaN)) {
    throw new Error(`unexpected non-IPv4 address ${ip}`);
  }
  const [a, b] = parts;
  if (a === 127) throw new Error(`blocked loopback ${ip}`);
  if (a === 10 || (a === 172 && b >= 16 && b <= 31) || (a === 192 && b === 168)) {
    throw new Error(`blocked RFC1918 ${ip}`);
  }
  if (a === 169 && b === 254) throw new Error(`blocked link-local ${ip}`);
  if (a === 100 && b >= 64 && b <= 127) throw new Error(`blocked CGNAT ${ip}`);
}

async function resolveSafe(hostname) {
  const r1 = await dnsPromises.lookup(hostname, { family: 4 });
  const r2 = await lookupAsync(hostname, { family: 4 });
  assert.equal(r1.address, r2.address);
  assertSafeIP(r1.address);
  return r1.address;
}

function pinnedRequest(targetURL, { method = "GET", headers = {}, body } = {}) {
  const u = new URL(targetURL);
  const isTLS = u.protocol === "https:";
  const port = Number(u.port || (isTLS ? 443 : 80));
  return resolveSafe(u.hostname).then((ip) => new Promise((resolve, reject) => {
    const req = (isTLS ? https : http).request({
      host: ip,
      port,
      path: u.pathname + u.search,
      method,
      servername: isTLS ? u.hostname : undefined,
      headers: { Host: u.host, ...headers },
    }, (res) => {
      let text = "";
      res.on("data", (c) => (text += c));
      res.on("end", () => resolve({ ip, status: res.statusCode, body: text }));
    });
    req.on("error", reject);
    if (body !== undefined) req.write(body);
    req.end();
  }));
}

const server = http.createServer((req, res) => {
  const send = (status, data) => {
    res.writeHead(status, { "Content-Type": "application/json" });
    res.end(JSON.stringify(data));
  };
  if (req.method === "GET" && req.url === "/health") return send(200, { ok: true });
  if (req.method === "GET" && req.url === "/internal-ping") {
    return send(200, { pong: true, host: req.headers.host });
  }
  if (req.method === "POST" && req.url === "/dispatch") {
    (async () => {
      try {
        const hook = await pinnedRequest("http://doppel-fake-webhooks/hooks/ssrf", {
          method: "POST",
          headers: { "Content-Type": "application/json", "X-Event": "ssrf.ok" },
          body: JSON.stringify({ via: "dns-pinned" }),
        });
        const slackPath = new URL(process.env.SLACK_WEBHOOK_URL).pathname;
        const slack = await pinnedRequest(`https://hooks.slack.com${slackPath}`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ text: "ssrf-safe slack delivery" }),
        });
        const self = await pinnedRequest("http://site.doppel.test/internal-ping");
        send(200, { hook, slack, self });
      } catch (err) {
        send(500, { error: String(err) });
      }
    })();
    return;
  }
  send(404, { error: "not found" });
});

server.listen(Number(process.env.PORT), () => console.log("DNS_APP_READY"));
