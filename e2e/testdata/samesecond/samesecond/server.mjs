// Code whose bugs show only when requests share the same second. A test plants them by naming them in `bug`, joined with "+":
//
// - tie: the newest note is picked by time alone, so notes saved in one second have no clear order.
// - cache: a one-second cache forgets which user it was for.
// - limit: the limit is 4 a second instead of 2.
// - strict: the limit is 1 a second instead of 2, which fails the scenario that needs 2.
// - once: like tie, but only in the first run of this checkout that hits it.
// - wait: a request waits for the clock to pass the first note's time.
// - boot: the app doesn't start when the clock stands still.
// - reboot: like tie, and the app starts only once when the clock stands still.
// - changed: saving a note answers differently whatever the clock does.
// - exit3: the scenario exits 3 whatever the clock does.
// - exit4: the scenario exits 4 when the clock stands still.
// - stuck: from the fourth run of this checkout with the clock standing still, the scenario's exit code never comes.
// - shuffle: notes with equal times are listed in an order doppel can't repeat, like a Go map's.
// - late, early: which of eight tied notes counts as the latest changes from run to run, as in unseeded code. The first three
//   runs of a checkout happen to pick only late notes, or only early ones.
// - count: the latest note comes with a number that differs in every run.
// - stamp: saving a note also answers with the time, in two formats doppel doesn't read as one.
// - upper: the total shows the user in capitals whatever the clock does.
import { createHash } from "node:crypto";
import { closeSync, existsSync, openSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { DatabaseSync } from "node:sqlite";

const bug = "";
const planted = (name) => bug.split("+").includes(name);
const clockStands = !process.env.DOPPEL_CLOCK_STEP_MS;
if (clockStands && (planted("boot") || (planted("reboot") && existsSync("samesecond/ran")))) process.exit(9);
if (clockStands && planted("reboot")) writeFileSync("samesecond/ran", "");
const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec("CREATE TABLE IF NOT EXISTS notes (id INTEGER PRIMARY KEY, body TEXT, created_at TEXT)");
const allowed = planted("limit") ? 4 : planted("strict") ? 1 : 2;
const cache = new Map();
let window = { start: 0, n: 0 };
let expires = 0;

const newest = (ties) => db.prepare(`SELECT body FROM notes ORDER BY created_at DESC, id ${ties} LIMIT 1`).get().body;
const firstRun = () => {
  const [a, b] = db.prepare("SELECT created_at FROM notes").all();
  if (a.created_at !== b.created_at || existsSync("samesecond/ran")) return false;
  writeFileSync("samesecond/ran", "");
  return true;
};

const stillRun = () => {
  for (let n = 1; ; n++) {
    try {
      closeSync(openSync(`samesecond/ran-${n}`, "wx"));
      return n;
    } catch (err) {
      if (err.code !== "EEXIST") throw err;
    }
  }
};

createServer(async (req, res) => {
  let body = "";
  for await (const chunk of req) body += chunk;
  const send = (status, value) => {
    res.writeHead(status, { "Content-Type": "application/json" });
    res.end(JSON.stringify(value));
  };
  const now = Date.now();
  switch (req.url) {
    case "/health":
      return send(200, {});
    case "/notes":
      db.prepare("INSERT INTO notes (body, created_at) VALUES (?, ?)").run(body, new Date(now).toISOString());
      return send(201, planted("changed") ? { saved: true } : planted("stamp") ? { token: Buffer.from(String(now)).toString("base64url"), hex: now.toString(16) } : {});
    case "/list": {
      const salt = new Map(db.prepare("SELECT id FROM notes").all().map(({ id }) => [id, createHash("sha256").update(`${process.pid} ${process.hrtime()} ${id}`).digest("hex")]));
      const tie = (a, b) => (planted("shuffle") ? (salt.get(a.id) < salt.get(b.id) ? -1 : 1) : b.id - a.id);
      const notes = db.prepare("SELECT id, body, created_at FROM notes").all();
      return send(200, notes.sort((a, b) => (a.created_at < b.created_at ? 1 : a.created_at > b.created_at ? -1 : tie(a, b))).map((n) => n.body));
    }
    case "/newest":
      if (planted("wait")) while (Date.now() <= Date.parse(db.prepare("SELECT created_at FROM notes").get().created_at)) await new Promise((r) => setTimeout(r, 20));
      return send(200, { newest: newest(planted("tie") || planted("reboot") || (planted("once") && firstRun()) ? "ASC" : "DESC") });
    case "/latest": {
      const picks = planted("late") ? [6, 8, 7, 2, 3, 6] : planted("early") ? [2, 1, 2, 7, 5, 3] : undefined;
      const run = clockStands && (picks || planted("count")) ? stillRun() : 0;
      const id = (run && picks?.[run - 1]) || 8;
      return send(200, { run: planted("count") ? run : 0, id, early: id < 5, newest: newest(planted("tie") ? "ASC" : "DESC") });
    }
    case "/total": {
      const key = planted("cache") ? "total" : body;
      const user = planted("upper") ? body.toUpperCase() : body;
      const hit = cache.get(key);
      if (hit && now - hit.at < 1000) return send(200, hit.value);
      cache.set(key, { at: now, value: { user } });
      return send(200, { user });
    }
    case "/try":
      if (now - window.start >= 1000) window = { start: now, n: 0 };
      return send(++window.n > allowed ? 429 : 200, {});
    case "/exit":
      if (clockStands && planted("stuck") && stillRun() >= 4) return;
      return send(200, { code: clockStands && planted("exit4") ? 4 : planted("exit3") ? 3 : 0 });
    case "/login":
      expires = now + 2000;
      return send(200, {});
    case "/expired":
      return send(200, { expired: now >= expires });
  }
  send(404, {});
}).listen(process.env.PORT, "127.0.0.1");
