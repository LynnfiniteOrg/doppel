// Two people sign in, one after the other, and Ana asks for a new password.
// Someone also registers an app.
const APP = process.env.APP_URL;

async function post(path, body) {
  const res = await fetch(APP + path, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(body) });
  console.log(path, res.status);
}

await post("/login", { name: "ana", password: "ana-made-up-pw1" });
await post("/login", { name: "ben", password: "ben-made-up-pw2" });
await post("/apps", {});
await post("/forgot", { name: "ana" });
const page = await fetch(APP + "/debug");
console.log("/debug", page.status);
