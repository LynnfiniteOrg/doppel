// Creates the catalog (a per-seat monthly plan and a one-time onboarding fee) and the app's own
// notification destination for subscription events, keeping their ids and its secret: all of it
// carries from the snapshot into every fork.
import { openDb, paddle } from "./common.mjs";

const db = openDb();
const save = db.prepare("INSERT INTO settings (key, value) VALUES (?, ?)");
const { data: product } = await paddle("POST", "/products", { name: "Team", tax_category: "saas" });
const { data: seat } = await paddle("POST", "/prices", {
  product_id: product.id, description: "Per seat, monthly", unit_price: { amount: "1200", currency_code: "USD" },
  billing_cycle: { interval: "month", frequency: 1 }, quantity: { minimum: 1, maximum: 50 },
});
const { data: onboarding } = await paddle("POST", "/prices", {
  product_id: product.id, description: "Onboarding", unit_price: { amount: "5000", currency_code: "USD" },
});
const { data: destination } = await paddle("POST", "/notification-settings", {
  description: "subscriptions", destination: "https://saas.example/webhooks/paddle-subscriptions", type: "url",
  subscribed_events: ["subscription.created", "subscription.updated", "subscription.canceled"],
});
save.run("seat_price", seat.id);
save.run("onboarding_price", onboarding.id);
save.run("destination_secret", destination.endpoint_secret_key);
