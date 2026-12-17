// Registers the platform's two webhook endpoints, as a marketplace does at install: one for its own
// events and a Connect one for its sellers' accounts. Their secrets carry into every fork.
import { openDb, stripe } from "./common.mjs";

const db = openDb();
const platform = await stripe.webhookEndpoints.create({
  url: "https://market.example/webhooks/stripe",
  enabled_events: ["checkout.session.completed", "transfer.created", "application_fee.created"],
});
const connect = await stripe.webhookEndpoints.create({
  url: "https://market.example/webhooks/connect",
  enabled_events: ["account.updated"],
  connect: true,
});
const set = db.prepare("INSERT INTO settings (key, value) VALUES (?, ?)");
set.run("platform_secret", platform.secret);
set.run("connect_secret", connect.secret);
