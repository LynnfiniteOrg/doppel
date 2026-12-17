// Three people log in with a code: one gets it wrong first, one asks again and gives up, one by
// email. The code is doppel's fixed Verify code, 123456.
const APP = process.env.APP_URL;

async function api(method, path, body) {
  const res = await fetch(APP + path, {
    method, headers: { "Content-Type": "application/json" }, body: body ? JSON.stringify(body) : undefined,
  });
  const out = await res.json();
  console.log(method, path, res.status, JSON.stringify(out));
  return out;
}

const ada = "+12025550142";
await api("POST", "/login/start", { contact: ada });
await api("POST", "/login/check", { contact: ada, code: "000000" });
await api("POST", "/login/check", { contact: ada, code: "123456" });
await api("POST", "/login/check", { contact: ada, code: "123456" }); // already approved

const bob = "+12025550143";
const first = await api("POST", "/login/start", { contact: bob });
await api("POST", "/login/start", { contact: bob }); // "send it again"
await api("POST", "/login/cancel", { sid: first.sid });
await api("POST", "/login/check", { contact: bob, code: "123456" });
await api("GET", `/login/${first.sid}`);

const cy = "cy@example.com";
await api("POST", "/login/start", { contact: cy, channel: "email" });
await api("POST", "/login/check", { contact: cy, code: "123456" });
