package shim

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/clock"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const clockServer = `
const http = require("node:http");
const cp = require("node:child_process");
const { Worker } = require("node:worker_threads");
const boot = Date.now();
const srv = http.createServer((req, res) => {
  const now = Date.now();
  const child = Number(cp.execFileSync(process.execPath, ["-e", "process.stdout.write(String(Date.now()))"], { encoding: "utf8" }));
  const w = new Worker("require('node:worker_threads').parentPort.postMessage(Date.now())", { eval: true });
  w.once("message", (worker) => {
    w.terminate();
    res.end(JSON.stringify({ boot, now, child, worker, date: new Date().getTime() }));
  });
});
srv.listen(0, "127.0.0.1", () => console.log(srv.address().port));
`

type clockSeen struct {
	Boot, Now, Child, Worker, Date int64
}

func startClockServer(t *testing.T, env []string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "server.cjs"), []byte(clockServer), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "server.cjs")
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	port, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	go io.Copy(io.Discard, out)
	return "http://127.0.0.1:" + strings.TrimSpace(port)
}

func ask(t *testing.T, client *http.Client, url, number string) clockSeen {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if number != "" {
		req.Header.Set(record.RequestHeader, number)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var s clockSeen
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestNodeShimSteppedClock(t *testing.T) {
	testNodeSteppedClock(t)
}

func TestNodeShimSteppedClockWithPreload(t *testing.T) {
	p := testPreload(t)
	testNodeSteppedClock(t, p.Variable+"="+p.Env(os.Getenv(p.Variable)))
}

func testNodeSteppedClock(t *testing.T, extra ...string) {
	t.Helper()
	base := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	clk, err := clock.Stepped(base, time.Second, filepath.Join(t.TempDir(), clock.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer clk.Close()
	env := append(nodeEnv(t, "DOPPEL_SEED=s/run/1/app"), extra...)
	for k, v := range clk.Env() {
		env = append(env, k+"="+v)
	}
	url := startClockServer(t, env)
	client := &http.Client{Transport: clk.Transport(nil)}
	at := func(n int64) int64 { return base.Add(time.Duration(n) * time.Second).UnixMilli() }
	check := func(what string, got clockSeen, now, child int64) {
		t.Helper()
		if got.Boot != at(0) || got.Now != at(now) || got.Worker != at(now) || got.Date != at(now) || got.Child != at(child) {
			t.Errorf("%s: %+v, want boot %d, app and worker %d, child %d", what, got, at(0), at(now), at(child))
		}
	}
	clk.At(1)
	check("unnumbered, file at 1", ask(t, client, url, ""), 1, 1)
	check("request 2", ask(t, client, url, "2"), 2, 2)
	check("delivery 2.w1", ask(t, client, url, "2.w1"), 2, 2)
	clk.At(4)
	check("unnumbered, file at 4", ask(t, client, url, ""), 2, 4)
	check("request 5", ask(t, client, url, "5"), 5, 5)
	check("request 3 after 5", ask(t, client, url, "3"), 5, 5)
}

func TestNodeShimMappedClock(t *testing.T) {
	p := testPreload(t)
	const observe = `
const fs = require("node:fs");
const file = process.env.DOPPEL_CLOCK_FILE;
const mode = process.env.TEST_CLOCK;
globalThis.originalNow = Date.now;
if (mode === "replace") {
  fs.renameSync(file, file + ".old");
  fs.copyFileSync(file + ".old", file);
}
if (mode === "override") Date.now = () => Date.parse(process.env.DOPPEL_CLOCK);
const read = fs.readSync;
let reads = 0;
fs.readSync = function (...args) {
  if (args[1]?.length === 16 && args[3] === 8) reads++;
  return read.apply(this, args);
};
globalThis.clockReads = () => reads;
`
	const check = `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const { Worker, isMainThread } = require("node:worker_threads");
assert.equal(process.env.DOPPEL_INTERNAL_MAPPED_CLOCK, undefined);
const base = Date.parse(process.env.DOPPEL_CLOCK);
const fd = fs.openSync(process.env.DOPPEL_CLOCK_FILE, "r+");
const buf = Buffer.alloc(8);
const before = clockReads();
const initial = isMainThread ? 0 : 2;
assert.equal(Date.now(), base + initial);
for (const step of [1, 0, 2]) {
  buf.writeBigInt64LE(BigInt(base + initial + step) * 1000000n);
  fs.writeSync(fd, buf, 0, 8, 0);
  assert.equal(Date.now(), base + initial + Math.max(step, 1));
  assert.equal(+new Date(), base + initial + Math.max(step, 1));
}
fs.closeSync(fd);
const blockedByMacOS = process.platform === "darwin" && originalNow() !== base + initial + 2;
if (process.env.TEST_CLOCK === "mapped" && !blockedByMacOS) {
  assert.equal(clockReads(), before);
  if (isMainThread) {
    require("node:child_process").execFileSync(process.execPath,
      ["-e", 'require("node:assert/strict").equal(process.env.DOPPEL_INTERNAL_MAPPED_CLOCK, undefined)'],
      { env: { ...process.env, NODE_OPTIONS: "" } });
    const worker = new Worker(__filename);
    worker.on("exit", code => {
      assert.equal(code, 0);
      assert.equal(Date.now(), base + 4);
    });
  }
} else {
  assert.ok(clockReads() > before);
}
`
	for _, mode := range []string{"mapped", "replace", "override", "empty"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			for name, body := range map[string]string{"observe.cjs": observe, "check.cjs": check} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			file := filepath.Join(dir, clock.FileName)
			size := 8
			if mode == "empty" {
				size = 0
			}
			if err := os.WriteFile(file, make([]byte, size), 0o600); err != nil {
				t.Fatal(err)
			}
			const base = "2026-01-05T09:00:00Z"
			env := nodeEnv(t, p.Variable+"="+p.Env(os.Getenv(p.Variable)), "TEST_CLOCK="+mode,
				"DOPPEL_CLOCK="+base, "DOPPEL_CLOCK_BASE="+base, "DOPPEL_CLOCK_STEP_MS=1", "DOPPEL_CLOCK_FILE="+file)
			for i, kv := range env {
				if opts, ok := strings.CutPrefix(kv, "NODE_OPTIONS="); ok {
					env[i] = "NODE_OPTIONS=--require=./observe.cjs " + opts
				}
			}
			runIn(t, dir, env, "check.cjs")
		})
	}
}

func TestNodeShimFixedClockIgnoresRequestNumbers(t *testing.T) {
	env := nodeEnv(t, "DOPPEL_SEED=s/run/1/app", "DOPPEL_CLOCK=2026-01-05T09:00:00Z")
	url := startClockServer(t, env)
	want := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC).UnixMilli()
	for _, n := range []string{"", "1", "7", "7.w2"} {
		got := ask(t, http.DefaultClient, url, n)
		if got.Boot != want || got.Now != want || got.Child != want || got.Worker != want || got.Date != want {
			t.Errorf("request %q: %+v, want %d everywhere", n, got, want)
		}
	}
}
