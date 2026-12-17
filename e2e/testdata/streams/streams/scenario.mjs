// Two requests, each making ids in the app, a worker and a child program.
for (let i = 0; i < 2; i++) {
  const res = await fetch(process.env.APP_URL + "/ids", { method: "POST" });
  const body = await res.text();
  if (!res.ok) throw new Error(`POST /ids: ${res.status} ${body}`);
  console.log(body);
}
