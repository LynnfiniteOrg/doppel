// Two members subscribe through Checkout in the legacy shape (one with a trial), then the first
// updates their card through a setup session. The hosted pages redirect to the app, which the
// scenario follows through APP_URL.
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

async function visit(link) {
  const res = await fetch(link, { redirect: "manual" });
  if (res.status !== 303) throw new Error(`${link}: ${res.status} ${await res.text()}`);
  const to = new URL(res.headers.get("location"));
  return to.pathname + to.search;
}

const ada = await api("POST", "/signup", { email: "ada@example.com" });
const bob = await api("POST", "/signup", { email: "bob@example.com" });

let { url } = await api("POST", "/checkout", { member_id: ada.id, plan: "plus" });
await api("GET", await visit(url));
({ url } = await api("POST", "/checkout", { member_id: bob.id, plan: "base", trial: true }));
await api("GET", await visit(url));

({ url } = await api("POST", `/members/${ada.id}/card`));
await api("GET", await visit(url));
