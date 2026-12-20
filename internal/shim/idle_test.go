package shim

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/appidle"
)

type idleApp struct {
	t     testing.TB
	mon   *appidle.Monitor
	cmd   *exec.Cmd
	stdin io.WriteCloser
	lines chan string
	dir   string
}

func startIdleApp(t testing.TB, script string, extra ...string) *idleApp {
	t.Helper()
	a := startIdleAppNow(t, script, extra...)
	for deadline := time.Now().Add(10 * time.Second); a.mon.Connected() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the program never connected to the control socket")
		}
	}
	return a
}

func startIdleAppNow(t testing.TB, script string, extra ...string) *idleApp {
	t.Helper()
	return startIdleProcess(t, func(dir string, control []string) *exec.Cmd {
		path := filepath.Join(dir, "app.cjs")
		if err := os.WriteFile(path, []byte(script), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("node", path)
		cmd.Env = nodeEnv(t, append(control, extra...)...)
		return cmd
	})
}

func startIdleProcess(t testing.TB, command func(string, []string) *exec.Cmd) *idleApp {
	t.Helper()
	mon, err := appidle.Listen()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mon.Close() })
	announceDir, err := mon.AnnounceDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cmd := command(dir, []string{"DOPPEL_CONTROL=" + mon.Addr(), "DOPPEL_CONTROL_DIR=" + announceDir, "DOPPEL_SEED=idle/run/1/app", "DIR=" + dir})
	cmd.Dir = dir
	setProcessGroup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			killProcessTree(cmd)
			cmd.Wait()
		}
		if t.Failed() && stderr.Len() > 0 {
			t.Logf("app stderr:\n%s", stderr.String())
		}
	})
	a := &idleApp{t: t, mon: mon, cmd: cmd, stdin: stdin, lines: make(chan string, 100), dir: dir}
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			a.lines <- sc.Text()
		}
		close(a.lines)
	}()
	return a
}

func (a *idleApp) line() string {
	a.t.Helper()
	select {
	case l, ok := <-a.lines:
		if !ok {
			a.t.Fatal("the program exited")
		}
		return l
	case <-time.After(30 * time.Second):
		a.t.Fatal("no output from the program")
	}
	return ""
}

func (a *idleApp) say(s string) {
	a.t.Helper()
	if _, err := io.WriteString(a.stdin, s+"\n"); err != nil {
		a.t.Fatal(err)
	}
}

func TestIdleCountsWork(t *testing.T) {
	a := startIdleApp(t, `
const fs = require("node:fs"), http = require("node:http"), net = require("node:net"), crypto = require("node:crypto");
const tp = require("node:timers/promises");
const { spawn } = require("node:child_process");
const { Worker } = require("node:worker_threads");
const { once } = require("node:events");
const status = process[Symbol.for("doppel.idle")];
let port;
const snap = () => status().pending.map((p) => p.replaceAll(String(port), "PORT"));
const kids = () => status().children.map((c) => c.what.replace(/\d+/g, "N"));
const tick = () => new Promise((r) => setImmediate(r));
let arrived, release;
const server = http.createServer((req, res) => {
  release = () => res.end("done");
  arrived();
});
// Started before doppel first asks: part of the app's startup, never counted.
const bootChild = spawn(process.execPath, ["-e", "setInterval(() => {}, 1000)"], { stdio: "ignore" });
const bootWorker = new Worker("require('node:worker_threads').parentPort.on('message', () => {})", { eval: true });
const cases = {
  async timeout() { setTimeout(function later() {}, 20); const during = snap(); await new Promise((r) => setTimeout(r, 40)); return { during, after: snap() }; },
  async cleared() { const t = setTimeout(function later() {}, 300); const during = snap(); clearTimeout(t); return { during, after: snap() }; },
  async clearedById() { const t = setTimeout(function later() {}, 300); const during = snap(); clearTimeout(+t); return { during, after: snap() }; },
  async promises() { const p = tp.setTimeout(20); const during = snap(); await p; return { during, after: snap() }; },
  async immediate() { setImmediate(function soon() {}); const during = snap(); await tick(); return { during, after: snap() }; },
  async fsCallback() { let during; await new Promise((r) => { fs.readFile(__filename, () => r()); during = snap(); }); return { during, after: snap() }; },
  async fsWrite() { let during; await new Promise((r) => { fs.writeFile(process.env.DIR + "/out.txt", "x", () => r()); during = snap(); }); return { during, after: snap() }; },
  async fsPromises() { const p = fs.promises.stat(__filename); const during = snap(); await p; return { during, after: snap() }; },
  async fileHandle() {
    const h = await fs.promises.open(__filename);
    const p = h.read(Buffer.alloc(10), 0, 10, 0);
    const during = snap();
    await p;
    await h.close();
    return { during, after: snap() };
  },
  async crypto() { let during; await new Promise((r) => { crypto.pbkdf2("p", "s", 1000, 32, "sha256", () => r()); during = snap(); }); return { during, after: snap() }; },
  async http() {
    const got = new Promise((r) => { arrived = r; });
    const req = http.get("http://127.0.0.1:" + port + "/slow", (res) => res.resume());
    await got;
    const during = snap();
    release();
    await once(req, "close");
    await tick();
    return { during, after: snap() };
  },
  async fetch() {
    const got = new Promise((r) => { arrived = r; });
    const p = fetch("http://127.0.0.1:" + port + "/slow").then((r) => r.text());
    await got;
    const during = snap();
    release();
    await p;
    await tick();
    return { during, after: snap() };
  },
  async child() { const c = spawn(process.execPath, ["-e", "setTimeout(() => {}, 100)"], { stdio: "ignore" }); const during = kids(); await once(c, "close"); return { during, after: kids() }; },
  async worker() { const w = new Worker("setTimeout(() => {}, 100)", { eval: true }); const during = kids(); await once(w, "exit"); return { during, after: kids() }; },
  // Never counted.
  async interval() { const i = setInterval(() => {}, 10); const during = snap(); clearInterval(i); return { during, after: snap() }; },
  async longTimeout() { const t = setTimeout(() => {}, 5000); const during = snap(); clearTimeout(t); return { during, after: snap() }; },
  async unref() { const t = setTimeout(() => {}, 200).unref(); const during = snap(); clearTimeout(t); return { during, after: snap() }; },
  async rearmed() {
    const seen = [];
    let n = 0;
    await new Promise((r) => {
      (function again() {
        if (++n === 4) return r();
        setTimeout(again, 5);
        seen.push(snap());
      })();
    });
    return { during: seen, after: snap() };
  },
  async socket() { const s = net.connect(port, "127.0.0.1"); await once(s, "connect"); await tick(); const during = snap(); s.destroy(); return { during, after: snap() }; },
  async watcher() { const w = fs.watch(process.env.DIR); const during = snap(); w.close(); return { during, after: snap() }; },
  async boot() { return { during: kids(), after: snap() }; },
};
server.listen(0, "127.0.0.1", async () => {
  port = server.address().port;
  console.log("listening");
  await once(process.stdin, "data");
  const out = {};
  for (const [name, run] of Object.entries(cases)) out[name] = await run();
  if (bootChild.exitCode === null && bootChild.signalCode === null) {
    const exited = once(bootChild, "exit");
    bootChild.kill();
    await exited;
  }
  await bootWorker.terminate();
  server.close();
  console.log(JSON.stringify(out));
  process.stdin.destroy();
});
`)
	if l := a.line(); l != "listening" {
		t.Fatalf("got %q", l)
	}
	if r := a.mon.Wait(5 * time.Second); !r.Idle {
		t.Fatalf("not idle after startup: %v", r.Pending)
	}
	a.say("go")
	var got map[string]struct {
		During json.RawMessage `json:"during"`
		After  []string        `json:"after"`
	}
	if err := json.Unmarshal([]byte(a.line()), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"timeout":     `["setTimeout 20 ms (later)"]`,
		"cleared":     `["setTimeout 300 ms (later)"]`,
		"clearedById": `["setTimeout 300 ms (later)"]`,
		"promises":    `["timers/promises setTimeout 20 ms"]`,
		"immediate":   `["setImmediate (soon)"]`,
		"fsCallback":  `["fs.readFile"]`,
		"fsWrite":     `["fs.writeFile"]`,
		"fsPromises":  `["fs.promises.stat"]`,
		"fileHandle":  `["FileHandle.read"]`,
		"crypto":      `["crypto.pbkdf2"]`,
		"http":        `["incoming request GET /slow","outgoing request GET http://127.0.0.1:PORT/slow"]`,
		"fetch":       `["fetch GET http://127.0.0.1:PORT/slow","incoming request GET /slow"]`,
		"interval":    `[]`,
		"longTimeout": `[]`,
		"unref":       `[]`,
		"rearmed":     `[["setTimeout 5 ms (again)"],[],[]]`,
		"socket":      `[]`,
		"watcher":     `[]`,
		"boot":        `[]`,
	}
	for name, w := range want {
		c, ok := got[name]
		if !ok {
			t.Errorf("%s: no result", name)
			continue
		}
		during := string(c.During)
		if name == "http" || name == "fetch" {
			var list []string
			json.Unmarshal(c.During, &list)
			sortStrings(list)
			b, _ := json.Marshal(list)
			during = string(b)
		}
		if name == "fsWrite" {
			during = strings.Replace(during, `,"fs.open"`, "", 1)
		}
		if during != w {
			t.Errorf("%s: pending while it runs %s, want %s", name, during, w)
		}
		if len(c.After) != 0 {
			t.Errorf("%s: still pending after it ended: %v", name, c.After)
		}
	}
	for _, name := range []string{"child", "worker"} {
		var during []string
		json.Unmarshal(got[name].During, &during)
		prefix := map[string]string{"child": "child process node", "worker": "worker thread N"}[name]
		if len(during) != 1 || !strings.HasPrefix(during[0], prefix) {
			t.Errorf("%s: children while it runs %v, want one %q", name, during, prefix)
		}
		if len(got[name].After) != 0 {
			t.Errorf("%s: still listed after it exited: %v", name, got[name].After)
		}
	}
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func TestIdleWaitSeesWorkAfterResponse(t *testing.T) {
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(30 * time.Millisecond)
		fmt.Fprint(w, "ok")
	}))
	defer sink.Close()
	a := startIdleApp(t, `
const http = require("node:http"), fs = require("node:fs");
setInterval(() => {}, 50); // a repeating timer the app keeps: never waited for
const marker = process.env.DIR + "/outcome";
http.createServer((req, res) => {
  res.end("published");
  setImmediate(async () => {
    const end = performance.now() + 120;
    while (performance.now() < end) {} // serializing, longer than any quiet period
    const r = await fetch(process.env.SINK);
    await r.text();
    fs.writeFileSync(marker, String(r.status));
  });
}).listen(0, "127.0.0.1", function () { console.log(this.address().port); });
`, "SINK="+sink.URL)
	port := a.line()
	marker := filepath.Join(a.dir, "outcome")
	early := 0
	for i := 0; i < 5; i++ {
		os.Remove(marker)
		resp, err := http.Post("http://127.0.0.1:"+port+"/publish", "text/plain", nil)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if _, err := os.Stat(marker); err != nil {
			early++
		}
		start := time.Now()
		r := a.mon.Wait(5 * time.Second)
		if !r.Idle {
			t.Fatalf("not idle: %v", r.Pending)
		}
		if b, err := os.ReadFile(marker); err != nil || string(b) != "200" {
			t.Fatalf("iteration %d: the wait returned after %s, before the app wrote its outcome (%q, %v)", i, time.Since(start), b, err)
		}
	}
	if early != 5 {
		t.Errorf("the outcome was there at once %d times of 5; the test needs the work to outlast the response", 5-early)
	}
}

func TestIdleWaitLimit(t *testing.T) {
	a := startIdleApp(t, `
async function poll() { await null; setTimeout(poll, 10); }
poll();
console.log("started");
`)
	a.line()
	start := time.Now()
	r := a.mon.Wait(300 * time.Millisecond)
	took := time.Since(start)
	if r.Idle || len(r.Pending) != 1 || r.Pending[0] != "setTimeout 10 ms (poll)" {
		t.Fatalf("want one pending timer, got %+v", r)
	}
	if took < 300*time.Millisecond || took > 1500*time.Millisecond {
		t.Errorf("waited %s for a 300ms limit", took)
	}
}

func TestIdleWaitBlockedLoop(t *testing.T) {
	a := startIdleApp(t, `
process.stdin.on("data", () => {
  console.log("spinning");
  const end = performance.now() + 2000;
  while (performance.now() < end) {}
});
console.log("ready");
`)
	a.line()
	if r := a.mon.Wait(5 * time.Second); !r.Idle {
		t.Fatalf("not idle at start: %v", r.Pending)
	}
	a.say("spin")
	a.line()
	start := time.Now()
	r := a.mon.Wait(200 * time.Millisecond)
	if r.Idle || len(r.Pending) != 1 || !strings.Contains(r.Pending[0], "event loop is busy") {
		t.Fatalf("want a busy event loop, got %+v", r)
	}
	if took := time.Since(start); took > 1500*time.Millisecond {
		t.Errorf("waited %s for a 200ms limit", took)
	}
}

func TestIdleWaitChildrenAndWorkers(t *testing.T) {
	a := startIdleApp(t, `
const { spawn } = require("node:child_process");
const { Worker } = require("node:worker_threads");
const fs = require("node:fs");
const dir = process.env.DIR;
const pool = new Worker(`+"`"+`
const { parentPort } = require("node:worker_threads");
parentPort.on("message", (n) => {
  setTimeout(() => parentPort.postMessage(n * 2), 150);
});
`+"`"+`, { eval: true });
pool.on("message", (v) => fs.writeFileSync(dir + "/pool", String(v)));
const later = (name) => "setTimeout(() => require('node:fs').writeFileSync(" + JSON.stringify(dir + "/" + name) + ", 'done'), 300)";
process.stdin.on("data", (d) => {
  const what = String(d).trim();
  if (what === "node") spawn(process.execPath, ["-e", later("node")], { stdio: "ignore" });
  // No shim and no control address: it never reports, as a program in another language wouldn't.
  if (what === "plain") spawn(process.execPath, ["-e", later("plain")], { stdio: "ignore", env: { PATH: process.env.PATH, SystemRoot: process.env.SystemRoot ?? "" } });
  if (what === "worker") new Worker(later("worker"), { eval: true });
  if (what === "pool") pool.postMessage(21);
  console.log("started " + what);
});
console.log("ready");
`)
	a.line()
	start := time.Now()
	if r := a.mon.Wait(5 * time.Second); !r.Idle {
		t.Fatalf("not idle at start: %v", r.Pending)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("an idle pool held the first wait for %s", took)
	}
	for _, what := range []string{"node", "plain", "worker", "pool"} {
		a.say(what)
		a.line()
		r := a.mon.Wait(10 * time.Second)
		if !r.Idle {
			t.Fatalf("%s: not idle: %v", what, r.Pending)
		}
		b, err := os.ReadFile(filepath.Join(a.dir, what))
		if err != nil {
			t.Fatalf("%s: the wait ended before the work did", what)
		}
		if what == "pool" && string(b) != "42" {
			t.Fatalf("pool: %q", b)
		}
	}
}

func TestIdleBeforeTheProgramConnects(t *testing.T) {
	a := startIdleAppNow(t, `
async function poll() { await null; setTimeout(poll, 10); }
poll();
console.log("started");
`)
	a.line()
	r := a.mon.Wait(300 * time.Millisecond)
	if r.Idle || len(r.Pending) != 1 || (r.Pending[0] != "setTimeout 10 ms (poll)" && !strings.Contains(r.Pending[0], "has started and not yet connected to doppel")) {
		t.Fatalf("want the program busy, got %+v", r)
	}
}

func TestIdleOnceTheProgramConnects(t *testing.T) {
	a := startIdleAppNow(t, `console.log("started"); setInterval(() => {}, 1000);`)
	a.line()
	if r := a.mon.Wait(5 * time.Second); !r.Idle {
		t.Fatalf("%+v", r)
	}
}

func TestIdleAnnouncementsComeAndGo(t *testing.T) {
	a := startIdleApp(t, `
const fs = require("node:fs");
const { Worker } = require("node:worker_threads");
const list = () => fs.readdirSync(process.env.DOPPEL_CONTROL_DIR).sort().join(",");
console.log(list());
const w = new Worker("setTimeout(() => {}, 50)", { eval: true });
w.on("online", () => console.log(list()));
w.on("exit", () => console.log(list()));
process.stdin.on("data", () => process.exit(0));
`)
	pid := a.cmd.Process.Pid
	own := fmt.Sprintf("thread-%d", pid)
	if got := a.line(); got != own {
		t.Fatalf("at load: %q, want %q", got, own)
	}
	if got := a.line(); !strings.HasPrefix(got, own+",thread-"+strconv.Itoa(pid)+"-") {
		t.Fatalf("with a worker running: %q", got)
	}
	if got := a.line(); got != own {
		t.Fatalf("after the worker exited: %q, want %q", got, own)
	}
	a.say("exit")
	a.cmd.Wait()
	ann, _ := a.mon.AnnounceDir()
	if entries, _ := os.ReadDir(ann); len(entries) != 0 {
		t.Fatalf("after the program exited: %v", entries)
	}
}

func TestIdleWaitDoesNotKeepUnrefdChildAlive(t *testing.T) {
	a := startIdleApp(t, `
const http = require("node:http");
const socks = [];
const server = http.createServer((req, res) => {
  console.log("holding");
});
server.on("connection", (s) => socks.push(s));
server.listen(0, "127.0.0.1", () => {
  const req = http.get("http://127.0.0.1:" + server.address().port + "/hold", () => {});
  req.on("error", () => {});
  req.on("socket", (s) => socks.push(s));
});
process.stdin.on("data", (d) => {
  if (String(d).trim() !== "unref") return;
  for (const s of socks) s.unref();
  server.unref();
  process.stdin.unref();
});
`)
	if got := a.line(); got != "holding" {
		t.Fatalf("got %q, want holding", got)
	}
	if r := a.mon.Wait(100 * time.Millisecond); r.Idle {
		t.Fatalf("expected non-idle while response is open, got %+v", r)
	}
	done := make(chan error, 1)
	go func() {
		done <- a.cmd.Wait()
	}()
	a.say("unref")
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("child exited with error after unref: %v", err)
		}
	case <-time.After(3 * time.Second):
		_ = a.cmd.Process.Kill()
		<-done
		t.Fatal("child process kept alive after unref while idle wait was active")
	}
}

const idleBatch = `
process.stdin.on("data", () => {
  function cancelBatch() {
    const probe = setTimeout(() => {}, 1000).unref();
    const deadlines = Array.from({ length: Number(process.env.BATCH) }, () => setTimeout(() => {}, 1000).unref());
    let inspections = 0;
    probe.hasRef = () => { inspections++; return false; };
    for (const deadline of deadlines) clearTimeout(deadline);
    console.log(inspections);
    clearTimeout(probe);
  }
  function waitForIdleCheck() {
    let waiting = false;
    const gate = setTimeout(() => waiting ? cancelBatch() : waitForIdleCheck(), 1);
    gate.hasRef = () => { waiting = true; return true; };
  }
  waitForIdleCheck();
  console.log("ready");
});
`

func runIdleBatch(a *idleApp) string {
	a.t.Helper()
	a.say("go")
	if got := a.line(); got != "ready" {
		a.t.Fatal(got)
	}
	if r := a.mon.Wait(5 * time.Second); !r.Idle {
		a.t.Fatalf("not idle: %v", r.Pending)
	}
	return a.line()
}

func TestIdleBatch(t *testing.T) {
	if got := runIdleBatch(startIdleApp(t, idleBatch, "BATCH=128")); got != "0" {
		t.Fatalf("inspected an unrelated timer %s times during synchronous cancellation", got)
	}
}

func BenchmarkIdleBatch(b *testing.B) {
	a := startIdleApp(b, idleBatch, "BATCH=5000")
	for b.Loop() {
		runIdleBatch(a)
	}
}
