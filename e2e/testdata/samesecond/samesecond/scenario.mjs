const app = process.env.DOPPEL_APP_URL;
const post = (path, body = "") => fetch(app + path, { method: "POST", body }).then(async (res) => ({ status: res.status, body: await res.json() }));

const scenarios = {
  async tie() {
    await post("/notes", "first");
    await post("/notes", "second");
    await post("/newest");
  },
  async list() {
    for (const n of ["a", "b", "c", "d", "e", "f"]) await post("/notes", n);
    await post("/list");
  },
  async latest() {
    for (const n of ["a", "b"]) await post("/notes", n);
    await post("/latest");
  },
  async cache() {
    await post("/total", "ann");
    await post("/total", "bob");
  },
  async limit() {
    for (let i = 0; i < 4; i++) await post("/try");
  },
  async burst() {
    await Promise.all([1, 2, 3, 4].map(() => post("/try")));
  },
  async strict() {
    for (let i = 0; i < 2; i++) if ((await post("/try")).status !== 200) process.exit(3);
  },
  async exit() {
    process.exit((await post("/exit")).body.code);
  },
  async expiry() {
    await post("/login");
    for (let i = 0; i < 5; i++) if ((await post("/expired")).body.expired) return;
    process.exit(4);
  },
  async poll() {
    await post("/login");
    while (!(await post("/expired")).body.expired) await new Promise((r) => setTimeout(r, 20));
  },
};
await scenarios[process.argv[2]]();
