// Keep the copy under the booking app so Node can use its installed dependencies.
import { copyFileSync, existsSync, mkdirSync, readFileSync, readdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

process.chdir(import.meta.dirname);
const demo = ".doppel-no-refund";
if (existsSync(demo)) {
  console.error(`${demo} already exists. Run the check on that copy or rename it to start over.`);
  process.exit(1);
}
const server = readFileSync("src/server.ts", "utf8");
const refund = "await stripe.refunds.create({ payment_intent: String(booking.payment_intent_id) });";
if (server.split(refund).length !== 2) {
  throw new Error("Expected one refund call in src/server.ts. Check the booking example before running this demo.");
}

mkdirSync(demo);
mkdirSync(join(demo, "src"));
for (const name of ["doppel.json", "doppel.postgres.json", "package.json", "scenario.ts", "scenario-double-booking.ts"]) {
  copyFileSync(name, join(demo, name));
}
for (const name of readdirSync("src")) {
  if (name !== "server.ts" && (name.endsWith(".ts") || name === "prepared.cjs")) {
    copyFileSync(join("src", name), join(demo, "src", name));
  }
}
writeFileSync(join(demo, "src", "server.ts"), server.replace(refund, "// Refund omitted for the demo."));
console.log(`Created ${demo} without the Stripe refund call.`);
