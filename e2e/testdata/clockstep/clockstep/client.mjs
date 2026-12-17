// What the seed and the scenario both do: charge, report the time this process sees, edit and let
// the debounced save fire. The fixed pauses are real time only: they give the debounce's timer the
// chance to fire after the request that moved the clock and before the next one, and they change no
// value either fork sees.
const app = process.env.DOPPEL_APP_URL;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const post = async (path) => {
  const res = await fetch(app + path, { method: "POST" });
  const body = await res.text();
  if (!res.ok) throw new Error(`POST ${path}: ${res.status} ${body}`);
  return body;
};

export async function exercise() {
  for (let i = 0; i < 3; i++) {
    await post("/charge?n=5");
    await post(`/client?at=${Date.now()}`);
  }
  await post("/edit");
  await sleep(700); // the debounce's timer fires and re-arms: no clock time has passed
  await post("/ping"); // the clock moves; the timer's next firing saves
  await sleep(700);
  await post(`/client?at=${Date.now()}`);
}
