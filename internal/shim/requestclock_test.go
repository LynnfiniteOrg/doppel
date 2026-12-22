package shim

import (
	"encoding/binary"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

const headerClockServer = `
const http = require("node:http"), https = require("node:https"), http2 = require("node:http2");
const fs = require("node:fs");
const crypto = require("node:crypto");
const out = {};
let secondArrived;
const second = new Promise((r) => (secondArrived = r));

async function handle(req, res) {
  const now = Date.now();
  const seen = req.headers["doppel-request"] !== undefined || req.rawHeaders.some((h) => String(h).toLowerCase() === "doppel-request");
  const uuid = crypto.randomUUID();
  if (req.url === "/first") await second; // held until the second request has arrived
  if (req.url === "/second") secondArrived();
  res.end(JSON.stringify({ seen, now, uuid }));
}

const call = (mod, port, path, number) => new Promise((resolve, reject) => {
  const req = mod.request({ host: "127.0.0.1", port, path, headers: { "Doppel-Request": number }, agent: false, rejectUnauthorized: false }, (res) => {
    let s = "";
    res.setEncoding("utf8");
    res.on("data", (d) => (s += d));
    res.on("end", () => resolve(JSON.parse(s)));
  });
  req.on("error", reject);
  req.end();
});
const h2 = (port, number) => new Promise((resolve, reject) => {
  const client = http2.connect("http://127.0.0.1:" + port);
  client.on("error", reject);
  const req = client.request({ ":path": "/", "doppel-request": number });
  let s = "";
  req.setEncoding("utf8");
  req.on("data", (d) => (s += d));
  req.on("end", () => { client.close(); resolve(JSON.parse(s)); });
  req.end();
});
const listen = (srv) => new Promise((r) => srv.listen(0, "127.0.0.1", () => r(srv.address().port)));

async function main() {
  const plain = http.createServer(handle);
  const secure = https.createServer({ key: fs.readFileSync(process.env.TEST_KEY), cert: fs.readFileSync(process.env.TEST_CERT) }, handle);
  const core = http2.createServer();
  core.on("stream", (stream, headers) => {
    const now = Date.now();
    const seen = headers["doppel-request"] !== undefined;
    const uuid = crypto.randomUUID();
    stream.respond({ ":status": 200 });
    stream.end(JSON.stringify({ seen, now, uuid }));
  });
  const compat = http2.createServer(handle);
  const [p1, p2, p3, p4] = [await listen(plain), await listen(secure), await listen(core), await listen(compat)];
  out.http = await call(http, p1, "/", "3");
  out.https = await call(https, p2, "/", "5");
  out.http2 = await h2(p3, "7");
  out.http2compat = await h2(p4, "9");
  out.delivery = await call(http, p1, "/", "11.w1");
  out.poll = await call(http, p1, "/", "12.p3");
  [out.first, out.second] = await Promise.all([call(http, p1, "/first", "13"), new Promise((r) => setTimeout(r, 30)).then(() => call(http, p1, "/second", "14"))]);
  out.after = { now: Date.now() };
  for (const s of [plain, secure, core, compat]) s.close();
  console.log(JSON.stringify(out));
}
main().catch((e) => { console.error(e); process.exit(1); });
`

func TestNodeShimRequestHeaderReadOnce(t *testing.T) {
	dir, extra := requestsDir(t)
	if err := os.WriteFile(filepath.Join(dir, "clock.cjs"), []byte(headerClockServer), 0o644); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	const step = 1000
	clockFile := filepath.Join(dir, "clock.bin")
	buf := make([]byte, 16)
	binary.LittleEndian.PutUint64(buf, uint64(base.UnixNano()))
	binary.LittleEndian.PutUint64(buf[8:], uint64(base.UnixNano()))
	if err := os.WriteFile(clockFile, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	const key = "s/run/1/app"
	env := append(nodeEnv(t, extra...), "DOPPEL_SEED="+key, "DOPPEL_CLOCK="+base.Format(time.RFC3339),
		"DOPPEL_CLOCK_BASE="+base.Format(time.RFC3339), "DOPPEL_CLOCK_STEP_MS="+strconv.Itoa(step), "DOPPEL_CLOCK_FILE="+clockFile)
	cmd := exec.Command("node", "clock.cjs")
	cmd.Dir = dir
	cmd.Env = env
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	var got map[string]struct {
		Seen bool   `json:"seen"`
		Now  int64  `json:"now"`
		UUID string `json:"uuid"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	at := func(n int) int64 { return base.UnixMilli() + int64(n)*step }
	for name, n := range map[string]string{"http": "3", "https": "5", "http2": "7", "http2compat": "9", "delivery": "11.w1", "poll": "12.p3", "first": "13", "second": "14"} {
		r := got[name]
		if r.Seen {
			t.Errorf("%s: the handler saw the header", name)
		}
		number, _ := strconv.Atoi(trimDelivery(n))
		if r.Now != at(number) {
			t.Errorf("%s (request %s): the clock read %d, want %d", name, n, r.Now, at(number))
		}
		if want := streamDraws(t, env, dir, key+"/request/"+n+"#clock.cjs", "uuid")[0]; r.UUID != want {
			t.Errorf("%s (request %s): drew %s, want %s from its own stream", name, n, r.UUID, want)
		}
	}
	if got["after"].Now != at(14) {
		t.Errorf("after the requests the clock read %d, want %d", got["after"].Now, at(14))
	}
}

func trimDelivery(n string) string {
	for i := range n {
		if n[i] == '.' {
			return n[:i]
		}
	}
	return n
}
