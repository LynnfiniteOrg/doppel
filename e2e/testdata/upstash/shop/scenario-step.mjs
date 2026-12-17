// With clock_step (20 seconds a request, a 5-minute rate limit window): Ada's third order in a
// window is refused; a flash message set for 30 seconds is there one request later and gone two
// requests later; after a dozen more requests the window has rolled over and Ada may order again.
// Every request moves the clock; nothing waits in real time.
const APP = process.env.APP_URL;

async function call(method, path, body, want) {
  const res = await fetch(APP + path, { method, headers: { "Content-Type": "application/json" }, body: body && JSON.stringify(body) });
  const out = await res.text();
  console.log(method, path, res.status, out);
  if (res.status !== want) throw new Error(`${method} ${path}: ${res.status}, want ${want}: ${out}`);
  return JSON.parse(out);
}

await call("POST", "/orders", { customer: "ada", item: "chair", qty: 2 }, 201);
await call("POST", "/orders", { customer: "ada", item: "desk", qty: 1 }, 201);
await call("POST", "/orders", { customer: "ada", item: "rug", qty: 1 }, 429);

await call("POST", "/flash", undefined, 201);
const soon = await call("GET", "/flash", undefined, 200);
const later = await call("GET", "/flash", undefined, 200);
if (soon.flash !== "Order placed" || later.flash !== null) throw new Error(`flash: ${JSON.stringify([soon, later])}`);

for (let i = 0; i < 12; i++) await call("GET", "/health", undefined, 200);
await call("POST", "/orders", { customer: "ada", item: "rug", qty: 1 }, 201);
