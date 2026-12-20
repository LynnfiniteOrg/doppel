// Additional journeys against the unmodified Booking API and Doppel's provider fakes.
import assert from "node:assert/strict";

const base = process.env.APP_URL;
const journey = process.argv[2];

async function request(path, body, status = 200) {
  const response = await fetch(base + path, body ? {
    method: "POST", headers: {"content-type": "application/json"}, body: JSON.stringify(body),
  } : {});
  assert.equal(response.status, status, path);
  return response.json();
}

function customer(name, status = 201) {
  return request("/users", {name, email: name + "@example.com", phone: "+12025550142"}, status);
}

async function pay(user, slot) {
  const {booking} = await request("/bookings", {user_id: user.id, slot_id: slot.id}, 201);
  assert.equal(booking.status, "pending");
  assert.equal(booking.amount_cents, slot.price_cents);
  const path = "/bookings/" + booking.id;
  await request(path + "/pay", {payment_method: "pm_card_visa"});
  await request("/_doppel/wait");
  assert.equal((await request(path)).booking.status, "paid");
  return path;
}

async function refund(path) {
  assert.equal((await request(path + "/cancel", {})).booking.status, "cancelled");
  await request("/_doppel/wait");
}

switch (journey) {
  case "availability": {
    const {slots} = await request("/slots?limit=100");
    assert.equal(slots.length, 100);
    const room = slots[0].room_id;
    const filtered = await request("/slots?room_id=" + room);
    assert.equal(filtered.slots[0].id, slots[0].id);
    assert.ok(filtered.slots.every(slot => slot.room_id === room));
    break;
  }
  case "duplicate-signup": {
    await customer("robin");
    const refused = await customer("robin", 409);
    assert.equal(refused.error, "email already registered");
    break;
  }
  case "rebook": {
    const {slots} = await request("/slots?limit=5");
    const first = await pay(await customer("dee"), slots[0]);
    await refund(first);
    await request(first + "/cancel", {}, 409);
    const second = await pay(await customer("ali"), slots[0]);
    assert.notEqual(first, second);
    assert.equal((await request(first)).booking.status, "cancelled");
    break;
  }
  case "group-change": {
    const user = await customer("jo");
    const {slots} = await request("/slots?limit=6");
    assert.equal(slots.length, 6);
    const bookings = [];
    for (const slot of slots) bookings.push(await pay(user, slot));
    for (const i of [1, 3, 5]) await refund(bookings[i]);
    for (const [i, path] of bookings.entries()) {
      assert.equal((await request(path)).booking.status, i % 2 ? "cancelled" : "paid");
    }
    break;
  }
  default:
    throw new Error("Unknown journey");
}
console.log(JSON.stringify({verified: journey}));
