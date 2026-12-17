// A seed command that starts two Node programs in turn, each sending a different POST through the
// official SDK, which gives each POST an automatic Idempotency-Key from the program's random stream.
// Each program prints the key it sent. The programs get this one's flags: --experimental-sqlite, which
// node:sqlite needs before Node 22.13.
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import { stripeClient } from "./common.mjs";

const resource = process.argv[2];
if (!resource) {
  for (const r of ["products", "payment_intents"]) {
    process.stdout.write(execFileSync(process.execPath, [...process.execArgv, fileURLToPath(import.meta.url), r], { encoding: "utf8" }));
  }
} else {
  const stripe = stripeClient();
  stripe.once("request", (request) => console.log(`KEY ${resource} ${request.idempotency_key}`));
  if (resource === "products") await stripe.products.create({ name: "First program" });
  else await stripe.paymentIntents.create({ amount: 100, currency: "usd" });
}
