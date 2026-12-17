// Two users subscribe through Checkout's hosted page (one cancels first), change plan, cancel,
// and visit the customer portal. The hosted pages answer with a redirect to the app, which the
// scenario follows through APP_URL, as a browser would follow it to the app.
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

// visit opens a hosted Stripe page and returns where it redirects, as a path on the app.
async function visit(link) {
  const res = await fetch(link, { redirect: "manual" });
  if (res.status !== 303) throw new Error(`${link}: ${res.status} ${await res.text()}`);
  const to = new URL(res.headers.get("location"));
  return to.pathname + to.search;
}

const ada = await api("POST", "/signup", { email: "ada@example.com" });
const bob = await api("POST", "/signup", { email: "bob@example.com" });
await api("GET", "/pricing");

let { url } = await api("POST", "/checkout", { user_id: ada.id, plan: "plus" });
await api("GET", await visit(url));

({ url } = await api("POST", "/checkout", { user_id: bob.id, plan: "base" }));
await api("GET", await visit(url + "/cancel")); // back to pricing
({ url } = await api("POST", "/checkout", { user_id: bob.id, plan: "base" }));
await api("GET", await visit(url + "?email=bob%40example.com"));

await api("POST", `/users/${bob.id}/plan`, { plan: "plus" });
await api("POST", `/users/${ada.id}/cancel`);
({ url } = await api("POST", `/users/${ada.id}/portal`));
await api("GET", await visit(url));
await api("DELETE", `/users/${bob.id}/subscription`);
await api("GET", `/users/${bob.id}/invoices`);
