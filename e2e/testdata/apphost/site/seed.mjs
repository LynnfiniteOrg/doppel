// The seed sets the site up through its API, as its installer would. The site stores its own
// public URL in its settings.
const app = process.env.DOPPEL_APP_URL;
try {
  await fetch(process.env.SITE_URL + "/health");
  throw new Error("seed reached the stable URL directly");
} catch (e) {
  if (!e.cause?.message.includes("DOPPEL_APP_URL")) throw e;
}
const res = await fetch(app + "/setup", {
  method: "POST",
  headers: { "Content-Type": "application/json", Origin: new URL(app).origin },
  body: JSON.stringify({ title: "Doppel Site" }),
});
const out = await res.text();
if (!res.ok) throw new Error(`seed: ${res.status} ${out}`);
console.log(out);
