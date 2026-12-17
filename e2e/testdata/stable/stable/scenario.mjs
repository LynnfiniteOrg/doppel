// The scenario has the app deliver an event to every target it stored. With BARRIER_DIR set, runs
// started together wait for each other before delivering and again before finishing, so all their
// apps and fakes are up at once while the deliveries go out.
import { readdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

async function barrier(stage) {
  const dir = process.env.BARRIER_DIR;
  if (!dir) return;
  writeFileSync(join(dir, `${stage}-${process.env.DOPPEL_FORK}`), "");
  // Date is fixed by doppel's shim, so count the waits instead: at most two minutes.
  for (let i = 0; i < 2400; i++) {
    if (readdirSync(dir).filter((f) => f.startsWith(stage + "-")).length >= Number(process.env.BARRIER_COUNT)) return;
    await new Promise((r) => setTimeout(r, 50));
  }
  throw new Error(`barrier ${stage}: the other runs never arrived`);
}

await barrier("start");
const res = await fetch(process.env.APP_URL + "/deliver", { method: "POST" });
const out = await res.text();
if (!res.ok) throw new Error(`deliver: ${res.status} ${out}`);
console.log(out);
await barrier("done");
