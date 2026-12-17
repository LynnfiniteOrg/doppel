// The seed registers the fake's stable URL as a webhook target, as an app's admin would: the app
// stores it in its database and delivers a first ping to it while the snapshot is built.
const res = await fetch(process.env.DOPPEL_APP_URL + "/targets", {
  method: "POST",
  headers: { "Content-Type": "application/json" },
  body: JSON.stringify({ url: process.env.PROBE_URL + "/hooks" }),
});
const out = await res.text();
if (!res.ok) throw new Error(`seed: ${res.status} ${out}`);
console.log(out);
