// One trip in the snapshot, so forks continue from the fake's saved counters.
const res = await fetch(process.env.DOPPEL_APP_URL + "/trips", {
  method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ request: "A weekend of museums" }),
});
if (!res.ok) throw new Error(`seed: ${res.status} ${await res.text()}`);
