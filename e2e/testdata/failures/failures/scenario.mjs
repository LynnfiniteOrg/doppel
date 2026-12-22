import fs from "node:fs";

const RUNS = "runs";

const send = async (path, method = "GET", authorization = "") => {
  const res = await fetch(process.env.DOPPEL_APP_URL + path, { method, headers: { authorization } });
  return res.text();
};

const scenarios = {
  async good() { await send("/login", "POST"); },
  async crash() {
    await send("/latest");
    console.error("helper is not a function");
    process.exit(7);
  },
  async missing() { await send("/note"); },
  async expired() {
    const token = await send("/login", "POST");
    for (let i = 0; i < 30; i++) await send("/notes", "POST", token);
    await send("/report", "GET", token);
  },
  async logout() {
    const token = await send("/login", "POST");
    for (let i = 0; i < 3; i++) await send("/report", "GET", token);
    await send("/logout", "POST", token);
    await send("/report", "GET", token);
  },
  async fixed() {
    if (await send("/latest") === "first draft") process.exit(1);
  },
  async flaky() {
    await send("/latest");
    for (const run of ["base or branch", "branch or base", "control"]) {
      try { fs.writeFileSync(`${RUNS}/${run}`, "", { flag: "wx" }); } catch { continue; }
      if (run === "control") process.exit(1);
      return;
    }
  },
  async stuck() {
    if (await send("/latest") === "third draft") setInterval(() => {}, 60_000);
  },
};

await scenarios[process.argv[2]]();
