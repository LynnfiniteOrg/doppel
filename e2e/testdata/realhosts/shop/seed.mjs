// One order while the snapshot is built, so the seed's calls reach the fakes by their real hosts
// too and every fork continues from the fakes' state.
const res = await fetch(process.env.DOPPEL_APP_URL + "/orders", {
  method: "POST", headers: { "content-type": "application/json" },
  body: JSON.stringify({ name: "Grace Hopper", email: "grace@example.com", phone: "+15551230000" }),
});
const text = await res.text();
if (res.status !== 201) throw new Error(`seed order: ${res.status} ${text}`);
console.log(text);
