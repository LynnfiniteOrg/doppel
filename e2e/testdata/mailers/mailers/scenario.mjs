// Two users sign up, everyone gets the newsletter, and the app reads back its deliveries.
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

await api("POST", "/signup", { email: "ada@example.com", name: "Ada" });
await api("POST", "/signup", { email: "bob@example.com", name: "Bob" });
await api("POST", "/newsletter");
await api("POST", "/deliveries");
