// Scenario: two people want the same slot. The first books and pays; the second is refused, and
// the slot stops being listed. Nothing is cancelled. Talks to APP_URL. Exits non-zero if the app
// does something unexpected.
const base = process.env.APP_URL ?? "http://127.0.0.1:3000";

async function call(method: string, path: string, body?: unknown, expect?: number): Promise<any> {
  const res = await fetch(base + path, {
    method,
    headers: body === undefined ? {} : { "content-type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const payload = await res.json();
  if (expect === undefined ? !res.ok : res.status !== expect) {
    throw new Error(`${method} ${path}: ${res.status} ${JSON.stringify(payload)}`);
  }
  return payload;
}

const ana = await call("POST", "/users", { email: "ana.okafor@example.com", name: "Ana Okafor", phone: "+12025550143" });
const lee = await call("POST", "/users", { email: "lee.chen@example.com", name: "Lee Chen", phone: "+12025550144" });
const { slots } = await call("GET", "/slots?limit=5");
if (slots.length === 0) throw new Error("no open slots");
const slot = slots[0];
const booked = await call("POST", "/bookings", { user_id: ana.id, slot_id: slot.id });
await call("POST", `/bookings/${booked.booking.id}/pay`, { payment_method: "pm_card_visa" });

// The booking turns paid when the payment webhook arrives.
let booking = (await call("GET", `/bookings/${booked.booking.id}`)).booking;
for (let i = 0; booking.status !== "paid" && i < 50; i++) {
  await new Promise((resolve) => setTimeout(resolve, 100));
  booking = (await call("GET", `/bookings/${booked.booking.id}`)).booking;
}
if (booking.status !== "paid") throw new Error(`booking never became paid: ${booking.status}`);

// The slot is taken: a second booking is refused and the slot is no longer listed as open.
const refused = await call("POST", "/bookings", { user_id: lee.id, slot_id: slot.id }, 409);
const after = await call("GET", "/slots?limit=5");
if (after.slots.some((s: { id: string }) => s.id === slot.id)) throw new Error("a booked slot is still listed as open");
console.log(JSON.stringify({ booking: booking.id, slot: slot.id, refused: refused.error }));
