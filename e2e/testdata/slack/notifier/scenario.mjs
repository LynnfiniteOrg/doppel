// Ada installs the notifier in the workspace (the fake's authorize page approves at once and
// redirects back), two deploys are announced, and the first is rolled back.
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

// Follow the install as a browser would: the app's link to Slack, then Slack's redirect back.
const toSlack = await fetch(APP + "/slack/install", { redirect: "manual" });
const approved = await fetch(toSlack.headers.get("location"), { redirect: "manual" });
if (approved.status !== 302) throw new Error(`authorize: ${approved.status} ${await approved.text()}`);
const back = new URL(approved.headers.get("location"));
await api("GET", back.pathname + back.search);

await api("POST", "/deploys", { service: "api", version: "v1.4.0", by: "bob@acme.test" });
await api("POST", "/deploys", { service: "web", version: "v2.0.1", by: "cy@acme.test" });
await api("POST", "/deploys/1/rollback");
