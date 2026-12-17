// A tablet subscribes during the run, the phone's subscription expires (the user cleared the
// browser's data), and two bookings are announced to every device. The second announcement meets a
// busy push service once, which the app retries.
import { control, register, subscribe } from "./common.mjs";

const APP = process.env.APP_URL;
const phone = (await (await fetch(APP + "/subscriptions")).json()).find((s) => s.device === "phone");

async function announce(booking) {
  const res = await fetch(APP + "/announce", {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(booking),
  });
  const out = await res.text();
  if (res.status !== 200) throw new Error(`announce: ${res.status} ${out}`);
  console.log("announce", out);
}

await register(APP, "tablet", await subscribe(process.env.VAPID_PUBLIC_KEY));
await control("/_doppel/subscriptions/expire", { endpoint: phone.endpoint });
await announce({ id: 41, room: "Ada", at: "09:00" });
await control("/_doppel/throttle", { count: 1, retry_after: 0 });
await announce({ id: 42, room: "Babbage", at: "14:30" });
