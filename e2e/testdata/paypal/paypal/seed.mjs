// Registers the app's own webhook for refunds, as an app does at install, and keeps its id: the
// registration and the id carry from the snapshot into every fork.
import { openDb, paypal } from "./common.mjs";

const db = openDb();
const { status, body } = await paypal("POST", "/v1/notifications/webhooks", {
  url: "https://bookings.example/webhooks/paypal-refunds",
  event_types: [{ name: "PAYMENT.CAPTURE.REFUNDED" }],
});
if (status !== 201) throw new Error(`register webhook: ${status} ${JSON.stringify(body)}`);
db.prepare("INSERT INTO settings (key, value) VALUES ('refund_webhook', ?)").run(body.id);
