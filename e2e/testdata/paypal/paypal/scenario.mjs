// Three guests book. Ada approves on PayPal and pays, then cancels a night (a refund); Bob cancels
// on PayPal's page; Cy's funding is declined at capture. The approve link points at doppel's fake,
// which redirects to the app, and the scenario follows the redirect through APP_URL as a browser
// would follow it to the app.
const APP = process.env.APP_URL;

async function api(method, path, body) {
  const res = await fetch(APP + path, {
    method, headers: { "Content-Type": "application/json" }, body: body ? JSON.stringify(body) : undefined,
  });
  const out = await res.json();
  if (!res.ok) throw new Error(`${method} ${path}: ${res.status} ${JSON.stringify(out)}`);
  console.log(method, path, JSON.stringify(out));
  return out;
}

// visit opens PayPal's page and returns where it redirects, as a path on the app.
async function visit(link) {
  const res = await fetch(link, { redirect: "manual" });
  if (res.status !== 302) throw new Error(`${link}: ${res.status} ${await res.text()}`);
  const to = new URL(res.headers.get("location"));
  return to.pathname + to.search;
}

const ada = await api("POST", "/bookings", { guest: "ada", nights: 3 });
await api("GET", await visit(ada.approve));
await api("POST", `/bookings/${ada.id}/cancel-night`);
await api("GET", `/bookings/${ada.id}`);

const bob = await api("POST", "/bookings", { guest: "bob", nights: 1 });
await api("GET", await visit(bob.approve.replace("/checkoutnow?", "/checkoutnow/cancel?")));

const cy = await api("POST", "/bookings", { guest: "cy", nights: 2 });
await api("GET", await visit(cy.approve + "&funding=declined"));
