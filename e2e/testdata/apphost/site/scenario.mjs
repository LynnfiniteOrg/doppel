// A staff member signs in and opens the dashboard, through doppel's recording proxy (APP_URL), as a
// browser would: with the proxy's origin, following the absolute redirect, keeping the cookie.
// Then the scenario tries the site's public URL directly, which only the app may use. With
// BARRIER_DIR set, runs started together wait for each other before and after, so their apps are
// up at once.
import { execFileSync } from "node:child_process";
import { readdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const APP = process.env.APP_URL;
const origin = new URL(APP).origin;

async function barrier(stage) {
  const dir = process.env.BARRIER_DIR;
  if (!dir) return;
  writeFileSync(join(dir, `${stage}-${process.env.DOPPEL_FORK}`), "");
  // Date is fixed by doppel's shim, so count the waits instead: at most two minutes.
  for (let i = 0; i < 2400; i++) {
    if (readdirSync(dir).filter((f) => f.startsWith(stage + "-")).length >= Number(process.env.BARRIER_COUNT)) return;
    await new Promise((r) => setTimeout(r, 50));
  }
  throw new Error(`barrier ${stage}: the other runs never arrived`);
}

const login = (from) => fetch(APP + "/login", {
  method: "POST", redirect: "manual",
  headers: { "Content-Type": "application/json", Origin: from },
  body: JSON.stringify({ name: "ada" }),
});

await barrier("start");
const out = {};
out.foreign = (await login("http://evil.test")).status;
const res = await login(origin);
out.login = res.status;
out.location = res.headers.get("location").replace(APP, "${APP_URL}");
out.cookie = res.headers.getSetCookie().join(" | ");
const page = await fetch(res.headers.get("location"), { headers: { Cookie: out.cookie.split(";")[0] } });
out.dashboard = page.status;
out.page = await page.json();
out.link = page.headers.get("link").replace(APP, "${APP_URL}");
try {
  await fetch(process.env.SITE_URL + "/health");
  out.direct = "connected";
} catch (e) {
  out.direct = e.cause?.message;
}
if (process.env.GO_CLIENT) {
  out.goDirect = execFileSync(process.env.GO_CLIENT, [process.env.SITE_URL + "/health", "{}"], { encoding: "utf8", timeout: 10000 });
}
console.log(JSON.stringify(out));
await barrier("done");
