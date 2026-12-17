// One ticket in the snapshot, so forks continue from the fake's saved counters.
const res = await fetch(process.env.DOPPEL_APP_URL + "/tickets", {
  method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ text: "Do you sell maps?" }),
});
if (!res.ok) throw new Error(`seed: ${res.status} ${await res.text()}`);
