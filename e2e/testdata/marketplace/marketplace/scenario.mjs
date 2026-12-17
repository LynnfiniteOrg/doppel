// A seller onboards through Stripe's hosted onboarding link and comes back to the marketplace; a
// buyer orders and pays through Checkout; the seller looks at their earnings. Stripe's pages are
// doppel's fake, which redirects to the app, and the scenario follows each redirect through APP_URL
// as a browser would follow it to the app.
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

// visit opens a Stripe page and returns where it redirects, as a path on the app.
async function visit(link) {
  const res = await fetch(link, { redirect: "manual" });
  if (res.status !== 303) throw new Error(`${link}: ${res.status} ${await res.text()}`);
  const to = new URL(res.headers.get("location"));
  return to.pathname + to.search;
}

const ada = await api("POST", "/sellers", { name: "Ada's Pottery", email: "ada@example.com" });
await api("GET", await visit(ada.onboard));
const order = await api("POST", "/orders", { seller: ada.id, item: "Pottery lesson", amount: 4500 });
await api("GET", await visit(order.pay));
await api("GET", `/sellers/${ada.id}/earnings`);
