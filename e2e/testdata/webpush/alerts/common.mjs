// What the alerts fixture's seed and scenario share: a browser's part. A page calls
// pushManager.subscribe() and posts the subscription to the app; doppel's fake push service mints
// the subscription instead, since a scenario has no browser.
export async function subscribe(applicationServerKey) {
  const res = await fetch(process.env.WEBPUSH_URL + "/_doppel/subscriptions", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ applicationServerKey }),
  });
  if (res.status !== 201) throw new Error(`subscribe: ${res.status} ${await res.text()}`);
  return res.json();
}

export async function control(path, body) {
  const res = await fetch(process.env.WEBPUSH_URL + path, {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body),
  });
  if (!res.ok) throw new Error(`${path}: ${res.status} ${await res.text()}`);
  return res.json();
}

export async function register(app, device, subscription) {
  const res = await fetch(app + "/subscriptions", {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ device, subscription }),
  });
  if (res.status !== 201) throw new Error(`register: ${res.status} ${await res.text()}`);
  console.log("registered", device, subscription.endpoint);
}
