const APP = process.env.APP_URL;
for (const text of ["Where is my order A-1001?", "Can I get a refund for a damaged book?", "You idiot."]) {
  const res = await fetch(APP + "/tickets", {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ text }),
  });
  const out = await res.json();
  if (!res.ok) throw new Error(`POST /tickets: ${res.status} ${JSON.stringify(out)}`);
  console.log("POST /tickets", JSON.stringify(out));
}
