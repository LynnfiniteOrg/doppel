// Scenario: sign up, find a slot, book it, pay, wait for the payment webhook, cancel.
// Talks to APP_URL. Exits non-zero if the app does something unexpected.
const base = process.env.APP_URL ?? "http://127.0.0.1:3000";

async function call(method: string, path: string, body?: unknown): Promise<any> {
  const res = await fetch(base + path, {
    method,
    headers: body === undefined ? {} : { "content-type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const payload = await res.json();
  if (!res.ok) throw new Error(`${method} ${path}: ${res.status} ${JSON.stringify(payload)}`);
  return payload;
}

const user = await call("POST", "/users", { email: "sam.rivera@example.com", name: "Sam Rivera", phone: "+12025550142" });
const { slots } = await call("GET", "/slots?limit=5");
if (slots.length === 0) throw new Error("no open slots");
const booked = await call("POST", "/bookings", { user_id: user.id, slot_id: slots[0].id });
await call("POST", `/bookings/${booked.booking.id}/pay`, { payment_method: "pm_card_visa" });

// The booking turns paid when the payment webhook arrives.
let booking = (await call("GET", `/bookings/${booked.booking.id}`)).booking;
for (let i = 0; booking.status !== "paid" && i < 50; i++) {
  await new Promise((resolve) => setTimeout(resolve, 100));
  booking = (await call("GET", `/bookings/${booked.booking.id}`)).booking;
}
if (booking.status !== "paid") throw new Error(`booking never became paid: ${booking.status}`);

const cancelled = (await call("POST", `/bookings/${booking.id}/cancel`)).booking;
console.log(JSON.stringify({ user: user.id, slot: slots[0].id, booking: booking.id, final_status: cancelled.status }));
