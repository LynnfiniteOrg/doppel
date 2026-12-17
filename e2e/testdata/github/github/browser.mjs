// Plays the browser for the seed and the scenario: follows the app to GitHub and back (the fake
// approves at once), keeping the app's session cookie.
const APP = process.env.APP_URL ?? process.env.DOPPEL_APP_URL;
const GITHUB = process.env.GITHUB_URL ?? process.env.DOPPEL_FAKE_GITHUB_URL;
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

export async function signIn(query = "") {
  let res = await get(APP + "/login" + query);
  if (res.status !== 302) throw new Error(`/login: ${res.status}`);
  res = await get(res.headers.get("location")); // GitHub's authorize page
  if (res.status !== 302) throw new Error(`authorize: ${res.status} ${await res.text()}`);
  const back = new URL(res.headers.get("location"));
  return show("callback", await get(APP + back.pathname + back.search));
}

export async function next(body) {
  const res = await fetch(GITHUB + "/_doppel/next-sign-in", { method: "POST", body: JSON.stringify(body) });
  if (!res.ok) throw new Error(`next-sign-in: ${res.status} ${await res.text()}`);
}
