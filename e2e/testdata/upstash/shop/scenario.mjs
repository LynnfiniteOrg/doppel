// Ada orders three times in a minute and Bob once; the shop allows two orders per customer per
// minute, so Ada's third is refused. Then the scenario lets the rate limit window run out, which the
// fixed clock never does by itself, and Ada orders again.
const APP = process.env.APP_URL;

async function post(url, body) {
  const res = await fetch(url, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  console.log("POST", new URL(url).pathname, res.status, await res.text());
  return res.status;
}

await post(APP + "/orders", { customer: "ada", item: "chair", qty: 2 });
await post(APP + "/orders", { customer: "ada", item: "desk", qty: 1 });
await post(APP + "/orders", { customer: "ada", item: "rug", qty: 1 });
await post(APP + "/orders", { customer: "bob", item: "chair", qty: 4 });
await post(process.env.UPSTASH_URL + "/_doppel/redis/expire", { keys: ["ratelimit:ada:29460060"] });
await post(APP + "/orders", { customer: "ada", item: "rug", qty: 1 });
