// Ada and Carol book free slots; Bob asks for one during office hours (Wednesday 10:00 London) and
// is refused. Then the calendar's owner adds a dentist appointment in Google Calendar, which the app
// hears about through its push channel.
const APP = process.env.APP_URL;

async function post(url, body, want) {
  const res = await fetch(url, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  const out = await res.text();
  console.log("POST", new URL(url).pathname, res.status, out);
  if (res.status !== want) throw new Error(`POST ${url}: ${res.status} ${out}`);
}

await post(APP + "/bookings", { guest: "Ada", start: "2026-01-06T14:00:00Z" }, 201);
await post(APP + "/bookings", { guest: "Bob", start: "2026-01-07T10:15:00Z" }, 409);
await post(APP + "/bookings", { guest: "Carol", start: "2026-01-06T15:00:00Z" }, 201);
await post(`${process.env.GCAL_URL}/_doppel/gcal/calendars/${encodeURIComponent(process.env.CALENDAR)}/events`,
  { summary: "Dentist", start: { dateTime: "2026-01-08T09:00:00Z" }, end: { dateTime: "2026-01-08T10:00:00Z" } }, 200);
