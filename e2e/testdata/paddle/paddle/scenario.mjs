// Ada buys three seats and pays at checkout; she adds two seats, gets part of her onboarding fee
// back and cancels at the period's end. Bob's card is declined, then he pays. Paddle's checkout runs
// in the browser with Paddle.js, so the scenario completes it on doppel's fake, as the buyer would.
const APP = process.env.APP_URL;
const FAKE = process.env.PADDLE_FAKE;

async function api(method, path, body) {
  const res = await fetch(APP + path, {
    method, headers: { "Content-Type": "application/json" }, body: body ? JSON.stringify(body) : undefined,
  });
  const out = await res.json();
  if (!res.ok) throw new Error(`${method} ${path}: ${res.status} ${JSON.stringify(out)}`);
  console.log(method, path, JSON.stringify(out));
  return out;
}

// pay completes a transaction's checkout as the buyer, with the options the fake takes.
async function pay(transaction, options) {
  const res = await fetch(`${FAKE}/_doppel/checkout/${transaction}`, { method: "POST", body: JSON.stringify(options) });
  const { data } = await res.json();
  if (!res.ok) throw new Error(`checkout ${transaction}: ${res.status}`);
  console.log("checkout", transaction, data.status);
}

const ada = await api("POST", "/checkout", { email: "ada@example.com", seats: 3 });
await pay(ada.transaction, { email: "ada@example.com", country_code: "DE", postal_code: "10115" });
await api("GET", `/users/${ada.id}`);
await api("POST", `/users/${ada.id}/seats`, { seats: 5 });
await api("POST", `/users/${ada.id}/refund`);
await api("POST", `/users/${ada.id}/cancel`);
await api("GET", `/users/${ada.id}`);

const bob = await api("POST", "/checkout", { email: "bob@example.com", seats: 1 });
await pay(bob.transaction, { email: "bob@example.com", outcome: "declined" });
await api("GET", `/users/${bob.id}`);
await pay(bob.transaction, {});
await api("GET", `/users/${bob.id}`);
