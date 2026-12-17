const APP = process.env.APP_URL;
for (const request of ["I want to fly somewhere sunny for three nights", "Plan a quiet overloaded week at home"]) {
  const res = await fetch(APP + "/trips", {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ request }),
  });
  const out = await res.json();
  if (!res.ok) throw new Error(`POST /trips: ${res.status} ${JSON.stringify(out)}`);
  console.log("POST /trips", JSON.stringify(out));
}
