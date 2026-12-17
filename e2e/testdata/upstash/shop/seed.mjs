// Carol orders before the snapshot: her keys, her rate limit window and her fulfilled order are in
// every fork.
const res = await fetch(process.env.DOPPEL_APP_URL + "/orders", {
  method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ customer: "carol", item: "lamp", qty: 1 }),
});
if (res.status !== 201) throw new Error(`seed order: ${res.status} ${await res.text()}`);
