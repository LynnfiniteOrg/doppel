// The scenario asks as Node's fetch does (it offers gzip and deflate, and decompresses), and once
// offering Brotli first, which doppel can't decode, so the app must not be offered it.
const APP = process.env.APP_URL;

for (const [path, init] of [
  ["/config", {}],
  ["/page", { headers: { "accept-encoding": "br, gzip;q=0.9" } }],
  ["/notes", { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify({ text: "first" }) }],
]) {
  const res = await fetch(APP + path, init);
  console.log(path, res.status, res.headers.get("content-encoding"), (await res.text()).length);
}
