// A user adds a third webhook target, one the sink answers 503 once (see doppel.webhooks.json), and
// two orders are placed, each delivered to every target the database holds: the two the seed
// stored and this one.
const APP = process.env.APP_URL;
const BASE = process.env.WEBHOOK_BASE;

async function post(path, body) {
  const res = await fetch(APP + path, {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body),
  });
  const out = await res.text();
  if (res.status !== 201) throw new Error(`POST ${path}: ${res.status} ${out}`);
  console.log("POST", path, out);
}

await post("/hooks", { url: `${BASE}/flaky/orders`, encoding: "json" });
for (const order of [{ item: "kettle", quantity: 1 }, { item: "mugs", quantity: 4 }]) await post("/orders", order);
