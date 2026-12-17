// Two orders, then the invoice list.
const app = process.env.APP_URL;
const post = async (body) => {
  const res = await fetch(app + "/orders", { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(body) });
  const text = await res.text();
  if (res.status !== 201) throw new Error(`order: ${res.status} ${text}`);
  console.log(text);
};
await post({ name: "Ada Lovelace", email: "ada@example.com", phone: "+15551230001" });
await post({ name: "Charles Babbage", email: "charles@example.com", phone: "+15551230002" });
const res = await fetch(app + "/invoices");
console.log(await res.text());
if (res.status !== 200) process.exit(1);
