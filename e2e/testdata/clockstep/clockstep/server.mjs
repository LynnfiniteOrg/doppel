// An app that measures elapsed time with the wall clock, as Ghost does:
//
// - POST /charge?n=K makes K Stripe calls through a token bucket that refills from Date.now(): 5
//   tokens, 10 a second. A call with no token re-queues itself every 11 ms; one still waiting after
//   400 ms of real time gives up as "stalled" (Ghost's waits forever).
// - POST /edit arms a debounced save, 300 ms, which compares Date.now() when its timer fires, as
//   lodash's debounce does, and arms again while too little clock time has passed.
// - POST /client?at=T records the time the caller (a seed or scenario command) saw.
// - POST /ping records a random UUID, drawn while handling the request.
// - GET /events lists what happened.
//
// Every event is saved with the time the app saw, and charges with the time the fake Stripe saw.
import { createServer } from "node:http";
import { DatabaseSync } from "node:sqlite";

const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec("CREATE TABLE IF NOT EXISTS events (seq INTEGER PRIMARY KEY, kind TEXT, at INTEGER, detail TEXT)");
const insert = db.prepare("INSERT INTO events (kind, at, detail) VALUES (?, ?, ?)");
const record = (kind, detail) => insert.run(kind, Date.now(), detail);

// The token bucket.
const capacity = 5, perSecond = 10;
let tokens = capacity, refilled = Date.now();
const take = () => {
  const now = Date.now();
  tokens = Math.min(capacity, tokens + ((now - refilled) / 1000) * perSecond);
  refilled = now;
  if (tokens < 1) return false;
  tokens -= 1;
  return true;
};
const limited = (call) => new Promise((resolve) => {
  const started = performance.now();
  const attempt = () => {
    if (take()) return resolve(call());
    if (performance.now() - started > 400) return resolve("stalled");
    setTimeout(attempt, 11);
  };
  attempt();
});

const stripe = async (i) => {
  const res = await fetch(process.env.STRIPE_URL + "/v1/customers", {
    method: "POST",
    headers: { Authorization: "Bearer sk_test_clock", "Content-Type": "application/x-www-form-urlencoded" },
    body: `description=call-${i}`,
  });
  const c = await res.json();
  return `${c.id} created=${c.created}`;
};

// The debounce.
const debounce = (fn, wait) => {
  let last, timer;
  const fire = () => {
    const elapsed = Date.now() - last;
    if (elapsed < wait) {
      timer = setTimeout(fire, wait - elapsed);
      return;
    }
    timer = undefined;
    fn();
  };
  return () => {
    last = Date.now();
    if (timer === undefined) timer = setTimeout(fire, wait);
  };
};
let edits = 0;
const save = debounce(() => record("saved", `after ${edits} edits`), 300);

createServer(async (req, res) => {
  const url = new URL(req.url, "http://app");
  if (url.pathname === "/health") return res.end("ok");
  try {
    if (req.method === "POST" && url.pathname === "/charge") {
      const n = Number(url.searchParams.get("n"));
      const out = [];
      for (let i = 0; i < n; i++) {
        const result = await limited(() => stripe(i));
        record("charge", result);
        out.push(result);
      }
      return res.end(JSON.stringify(out));
    }
    if (req.method === "POST" && url.pathname === "/edit") {
      edits++;
      record("edit", String(edits));
      save();
      return res.end("ok");
    }
    if (req.method === "POST" && url.pathname === "/client") {
      record("client", url.searchParams.get("at"));
      return res.end("ok");
    }
    if (req.method === "POST" && url.pathname === "/ping") {
      record("ping", crypto.randomUUID()); // drawn in this request's random stream
      return res.end("ok");
    }
    if (req.method === "GET" && url.pathname === "/events") {
      res.setHeader("Content-Type", "application/json");
      return res.end(JSON.stringify(db.prepare("SELECT * FROM events ORDER BY seq").all()));
    }
    res.statusCode = 404;
    res.end();
  } catch (err) {
    res.statusCode = 500;
    res.end(String(err.stack));
  }
}).listen(Number(process.env.PORT), "127.0.0.1");
