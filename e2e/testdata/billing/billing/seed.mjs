// Creates the plans in Stripe, as saas-starter's seed does: one product and one monthly price each.
import { openDb, stripeClient } from "./common.mjs";

openDb().close();
const stripe = stripeClient();
const base = await stripe.products.create({ name: "Base", description: "Base subscription plan" });
await stripe.prices.create({
  product: base.id, unit_amount: 800, currency: "usd", lookup_key: "base_monthly",
  recurring: { interval: "month", trial_period_days: 7 },
});
const plus = await stripe.products.create({ name: "Plus", description: "Plus subscription plan" });
await stripe.prices.create({
  product: plus.id, unit_amount: 1200, currency: "usd", lookup_key: "plus_monthly",
  recurring: { interval: "month" },
});
