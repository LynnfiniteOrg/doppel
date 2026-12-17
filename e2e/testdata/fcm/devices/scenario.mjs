// A laptop registers during the run, the tablet's app is uninstalled (its token unregistered at
// FCM), and a booking is announced to every device and to the bookings topic.
const APP = process.env.APP_URL;

async function post(url, body, want) {
  const res = await fetch(url, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  const out = await res.text();
  if (res.status !== want) throw new Error(`POST ${url}: ${res.status} ${out}`);
  console.log("POST", new URL(url).pathname, out);
}

await post(APP + "/devices", { device: "laptop", token: "laptop-token-1" }, 201);
await post(process.env.FCM_URL + "/_doppel/tokens/unregister", { token: "tablet-token-1" }, 200);
await post(APP + "/announce", { id: 42, room: "Babbage", at: "14:30" }, 200);
