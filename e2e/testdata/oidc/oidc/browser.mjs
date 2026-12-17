// Plays the browser for the seed and the scenario: follows the app to the provider and back
// (the fake approves at once), keeping the app's session cookie.
const APP = process.env.APP_URL ?? process.env.DOPPEL_APP_URL;
const OIDC = process.env.OIDC_URL ?? process.env.DOPPEL_FAKE_OIDC_URL;
let cookie = "";

export async function get(url, init = {}) {
  const res = await fetch(url, { redirect: "manual", ...init, headers: { ...(cookie ? { cookie } : {}), ...init.headers } });
  const set = res.headers.get("set-cookie");
  if (set) cookie = set.split(";")[0];
  return res;
}

export const app = (path) => APP + path;

export async function show(label, res) {
  const body = await res.json();
  console.log(label, res.status, JSON.stringify(body));
  return body;
}

// onApp turns a URL the provider sends the browser to into the same path on the app.
export const onApp = (link) => {
  const u = new URL(link);
  return APP + u.pathname + u.search;
};

export async function signIn(query = "") {
  let res = await get(APP + "/login" + query);
  if (res.status !== 302) throw new Error(`/login: ${res.status} ${await res.text()}`);
  res = await get(res.headers.get("location"));
  if (res.status === 302) return show("callback", await get(onApp(res.headers.get("location"))));
  // response_mode=form_post: the page posts the fields to the app.
  const page = await res.text();
  const action = /action="([^"]+)"/.exec(page)[1].replaceAll("&amp;", "&");
  const fields = new URLSearchParams();
  for (const [, name, value] of page.matchAll(/name="([^"]+)" value="([^"]*)"/g)) fields.set(name, value.replaceAll("&amp;", "&"));
  return show("callback", await get(onApp(action), {
    method: "POST", headers: { "Content-Type": "application/x-www-form-urlencoded" }, body: fields.toString(),
  }));
}

export async function next(body) {
  const res = await fetch(OIDC + "/_doppel/next-sign-in", { method: "POST", body: JSON.stringify(body) });
  if (!res.ok) throw new Error(`next-sign-in: ${res.status} ${await res.text()}`);
}
