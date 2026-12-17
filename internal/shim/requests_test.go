package shim

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const requestsLib = `
const crypto = require("node:crypto");
const hex = (b) => Buffer.from(b.buffer, b.byteOffset, b.byteLength).toString("hex");
const cb = (f) => new Promise((resolve, reject) => f((e, v) => (e ? reject(e) : resolve(v))));
const sources = {
  math: () => String(Math.random()),
  uuid: () => crypto.randomUUID(),
  bytes: () => crypto.randomBytes(6).toString("hex"),
  bytesCallback: async () => (await cb((done) => crypto.randomBytes(6, done))).toString("hex"),
  pseudoBytes: () => crypto.pseudoRandomBytes(6).toString("hex"),
  fillSync: () => hex(crypto.randomFillSync(Buffer.alloc(6))),
  fill: async () => hex(await cb((done) => crypto.randomFill(new Uint8Array(6), done))),
  int: () => String(crypto.randomInt(1e9)),
  intCallback: async () => String(await cb((done) => crypto.randomInt(5, 1e9, done))),
  getRandomValues: () => hex(globalThis.crypto.getRandomValues(new Uint8Array(6))),
  webcryptoValues: () => hex(crypto.webcrypto.getRandomValues(new Uint32Array(2))),
  webUUID: () => globalThis.crypto.randomUUID(),
};
exports.names = Object.keys(sources);
exports.sources = sources;
exports.draw = async (names) => {
  const out = [];
  for (const n of names) out.push(await sources[n]());
  return out;
};
if (require.main === module) exports.draw(process.argv.slice(2)).then((v) => console.log(JSON.stringify(v)));
`

const requestsServer = `
const http = require("node:http"), https = require("node:https"), http2 = require("node:http2");
const cp = require("node:child_process"), fs = require("node:fs");
const { Worker } = require("node:worker_threads");
const { names, sources, draw } = require("./lib.cjs");
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const out = { boot: { v: [sources.uuid()] } };
const sawHeader = (req) => req.headers["doppel-request"] !== undefined ||
  req.rawHeaders.some((h) => String(h).toLowerCase() === "doppel-request") ||
  (req.headersDistinct !== undefined && req.headersDistinct["doppel-request"] !== undefined);
let lateDone;
const late = new Promise((r) => (lateDone = r));
let port;

const call = (path, number, mod = http, p = port) => new Promise((resolve, reject) => {
  const headers = number === undefined ? {} : { "Doppel-Request": number };
  const req = mod.request({ host: "127.0.0.1", port: p, path, headers, agent: false, rejectUnauthorized: false }, (res) => {
    let s = "";
    res.setEncoding("utf8");
    res.on("data", (d) => (s += d));
    res.on("end", () => resolve(JSON.parse(s)));
  });
  req.on("error", reject);
  req.end();
});

async function handle(req, res) {
  const seen = sawHeader(req);
  const reply = (v) => res.end(JSON.stringify({ seen, v }));
  switch (req.url) {
    case "/all":
      return reply(await draw(names));
    case "/interleave": {
      const v = [];
      for (let i = 0; i < 3; i++) {
        v.push(sources.uuid());
        await sleep(15);
      }
      return reply(v);
    }
    case "/late":
      reply([sources.uuid()]);
      res.on("finish", () => setTimeout(() => lateDone(sources.uuid()), 40));
      return;
    case "/nested": {
      const a = sources.uuid();
      const inner = await call("/one", "7");
      return reply([a, inner.v[0], sources.uuid(), String(inner.seen)]);
    }
    case "/body": {
      // Body events come from the socket, after the handler has returned.
      let n = 0;
      req.on("data", () => n++);
      req.on("end", () => reply([sources.uuid()]));
      return;
    }
    case "/programs": {
      const script = 'console.log(JSON.stringify([process.env.DOPPEL_SEED, require("node:crypto").randomUUID()]))';
      const [key, uuid] = JSON.parse(cp.execFileSync(process.execPath, ["-e", script], { encoding: "utf8" }));
      const w = new Worker('require("node:worker_threads").parentPort.postMessage(require("node:crypto").randomUUID())', { eval: true });
      const worker = await new Promise((r) => w.once("message", r));
      await w.terminate();
      return reply([key, uuid, worker]);
    }
    default:
      return reply([sources.uuid()]);
  }
}

async function main() {
  const server = http.createServer(handle);
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  port = server.address().port;
  const secure = https.createServer({ key: fs.readFileSync(process.env.TEST_KEY), cert: fs.readFileSync(process.env.TEST_CERT) }, handle);
  await new Promise((r) => secure.listen(0, "127.0.0.1", r));
  // http2's core API: a stream and its headers.
  const core = http2.createServer();
  core.on("stream", (stream, headers) => {
    const seen = headers["doppel-request"] !== undefined;
    stream.respond({ ":status": 200 });
    setTimeout(() => stream.end(JSON.stringify({ seen, v: [sources.uuid()] })), 5);
  });
  await new Promise((r) => core.listen(0, "127.0.0.1", r));
  // http2's compatibility API: request and response.
  const compat = http2.createServer((req, res) => {
    const seen = req.headers["doppel-request"] !== undefined || req.rawHeaders.some((h) => String(h).toLowerCase() === "doppel-request");
    setTimeout(() => res.end(JSON.stringify({ seen, v: [sources.uuid()] })), 5);
  });
  await new Promise((r) => compat.listen(0, "127.0.0.1", r));
  const h2 = (srv, number) => new Promise((resolve, reject) => {
    const client = http2.connect("http://127.0.0.1:" + srv.address().port);
    client.on("error", reject);
    const req = client.request({ ":path": "/", "doppel-request": number });
    let s = "";
    req.setEncoding("utf8");
    req.on("data", (d) => (s += d));
    req.on("end", () => { client.close(); resolve(JSON.parse(s)); });
    req.end();
  });

  out.all = await call("/all", "1");
  [out.concurrentA, out.concurrentB] = await Promise.all([call("/interleave", "2"), call("/interleave", "3")]);
  out.late = await call("/late", "4");
  out.afterLate = await call("/one", "5");
  out.lateDraw = { seen: false, v: [await late] };
  out.nested = await call("/nested", "6");
  out.webhook = await call("/one", "8.w1");
  out.noHeader = await call("/one", undefined);
  out.body = await new Promise((resolve, reject) => {
    const req = http.request({ host: "127.0.0.1", port, path: "/body", method: "POST", headers: { "Doppel-Request": "9" }, agent: false }, (res) => {
      let s = "";
      res.on("data", (d) => (s += d));
      res.on("end", () => resolve(JSON.parse(s)));
    });
    req.on("error", reject);
    req.write("a");
    setTimeout(() => req.end("b"), 20);
  });
  out.programs = await call("/programs", "10");
  out.https = await call("/one", "11", https, secure.address().port);
  out.http2 = await h2(core, "12");
  out.http2compat = await h2(compat, "13");
  // Outside any request again: the thread's own stream, and its own count of programs.
  out.after = { v: [sources.uuid()] };
  out.childAfter = { v: JSON.parse(cp.execFileSync(process.execPath, ["-e", 'console.log(JSON.stringify([process.env.DOPPEL_SEED]))'], { encoding: "utf8" })) };
  for (const s of [server, secure, core, compat]) s.close();
  console.log(JSON.stringify(out));
}
main().catch((e) => { console.error(e); process.exit(1); });
`

type answer struct {
	Seen bool     `json:"seen"`
	V    []string `json:"v"`
}

func writeCert(t *testing.T, dir string) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
	os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), 0o600)
	return certFile, keyFile
}

func requestsDir(t *testing.T) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{"lib.cjs": requestsLib, "server.cjs": requestsServer} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cert, key := writeCert(t, dir)
	return dir, []string{"TEST_CERT=" + cert, "TEST_KEY=" + key}
}

func streamDraws(t *testing.T, env []string, dir, key string, names ...string) []string {
	t.Helper()
	cmd := exec.Command("node", append([]string{"lib.cjs"}, names...)...)
	cmd.Dir = dir
	cmd.Env = append(env, "DOPPEL_SEED="+key, "DOPPEL_STREAMS=process")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	var v []string
	if err := json.Unmarshal(out, &v); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return v
}

func runRequests(t *testing.T, dir string, env []string) (map[string]answer, string) {
	t.Helper()
	cmd := exec.Command("node", "server.cjs")
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	var got map[string]answer
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return got, string(out)
}

func sourceNames(t *testing.T, env []string, dir string) []string {
	t.Helper()
	cmd := exec.Command("node", "-p", `JSON.stringify(require("./lib.cjs").names)`)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	json.Unmarshal(out, &names)
	return names
}

func TestNodeShimStreamPerRequest(t *testing.T) {
	env := nodeEnv(t)
	dir, extra := requestsDir(t)
	env = append(env, extra...)
	const k = "s/run/1/app"
	got, raw := runRequests(t, dir, append(env, "DOPPEL_SEED="+k))
	if _, again := runRequests(t, dir, append(env, "DOPPEL_SEED="+k)); again != raw {
		t.Fatalf("two runs drew differently:\n%s\n%s", raw, again)
	}
	for name, a := range got {
		if a.Seen {
			t.Errorf("%s: the handler saw the Doppel-Request header", name)
		}
	}
	names := sourceNames(t, env, dir)
	uuids := func(key string, n int) []string {
		return streamDraws(t, env, dir, key, strings.Split(strings.Repeat("uuid ", n), " ")[:n]...)
	}
	req := func(n string) string { return k + "/request/" + n + "#lib.cjs" }
	expect := func(name string, got, want []string) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s drew %q, want %q", name, got, want)
		}
	}
	expect("request 1, every source", got["all"].V, streamDraws(t, env, dir, req("1"), names...))
	expect("request 2, concurrent", got["concurrentA"].V, uuids(req("2"), 3))
	expect("request 3, concurrent", got["concurrentB"].V, uuids(req("3"), 3))
	s4 := uuids(req("4"), 2)
	expect("request 4", got["late"].V, s4[:1])
	expect("request 4, after its response", got["lateDraw"].V, s4[1:])
	expect("request 5", got["afterLate"].V, uuids(req("5"), 1))
	s6 := uuids(req("6"), 2)
	expect("nested requests 6 and 7", got["nested"].V, []string{s6[0], uuids(req("7"), 1)[0], s6[1], "false"})
	expect("webhook 8.w1", got["webhook"].V, uuids(req("8.w1"), 1))
	expect("request 9's body events", got["body"].V, uuids(req("9"), 1))
	programs := got["programs"].V
	r10 := k + "/request/10"
	if len(programs) != 3 || programs[0] != r10+"/node.1" {
		t.Fatalf("request 10's child: %q, want the key %s/node.1", programs, r10)
	}
	expect("request 10's child", programs[1:2], uuids(r10+"/node.1#[eval]", 1))
	expect("request 10's worker", programs[2:], uuids(r10+"/w1#[worker eval]", 1))
	expect("https request 11", got["https"].V, uuids(req("11"), 1))
	expect("http2 stream 12", got["http2"].V, uuids(req("12"), 1))
	expect("http2 compatibility request 13", got["http2compat"].V, uuids(req("13"), 1))
	p := uuids(k+"#lib.cjs", 3)
	expect("startup", got["boot"].V, p[:1])
	expect("a request without the header", got["noHeader"].V, p[1:2])
	expect("after the requests", got["after"].V, p[2:])
	expect("a child started outside requests", got["childAfter"].V, []string{k + "/node.1"})
}

func TestNodeShimStreamPerRequestOff(t *testing.T) {
	env := nodeEnv(t)
	dir, extra := requestsDir(t)
	env = append(env, extra...)
	const k = "s/run/1/app"
	got, _ := runRequests(t, dir, append(env, "DOPPEL_SEED="+k, "DOPPEL_STREAMS=process"))
	for name, a := range got {
		if a.Seen {
			t.Errorf("%s: the handler saw the Doppel-Request header", name)
		}
	}
	names := sourceNames(t, env, dir)
	want := streamDraws(t, env, dir, k, append([]string{"uuid"}, names...)...)
	if !reflect.DeepEqual(append(got["boot"].V, got["all"].V...), want) {
		t.Errorf("startup and request 1 drew %q, want the process's stream %q", append(got["boot"].V, got["all"].V...), want)
	}
	if programs := got["programs"].V; len(programs) == 0 || !strings.HasPrefix(programs[0], k+"/node.") {
		t.Errorf("request 10's child got %q, want a key of the process's", programs)
	}
}
