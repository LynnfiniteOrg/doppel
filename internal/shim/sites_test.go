package shim

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const sitesServer = `
const http = require("node:http");
const draw = require("./app.cjs");
const query = require("querylib");
const turn = () => new Promise((r) => setImmediate(r));
const server = http.createServer(async (req, res) => {
  const app = [];
  const steps = [...process.env.ORDER];
  await Promise.all([
    (async () => { for (const s of steps) { if (s === "b") await turn(); app.push(draw()); await turn(); } })(),
    (async () => { for (const s of steps) { if (s === "a") await turn(); query(); await turn(); } })(),
  ]);
  res.end(JSON.stringify(app));
});
server.listen(0, "127.0.0.1", () => {
  const r = http.request({ port: server.address().port, headers: { "doppel-request": "1" } }, (res) => {
    let s = "";
    res.on("data", (d) => (s += d));
    res.on("end", () => { console.log(s); server.close(); });
  });
  r.end();
});
`

func sitesDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"server.cjs": sitesServer,
		"lib.cjs":    requestsLib,
		"app.cjs":    `module.exports = () => require("node:crypto").randomUUID();`,
		filepath.Join("node_modules", "querylib", "index.js"): `module.exports = () => { let id = ""; for (let i = 0; i < 21; i++) id += Math.floor(Math.random() * 64); return id; };`,
	}
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func sitesRun(t *testing.T, dir string, env []string, order string) []string {
	t.Helper()
	cmd := exec.Command("node", "server.cjs")
	cmd.Dir = dir
	cmd.Env = append(env, "ORDER="+order)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	var v []string
	if err := json.Unmarshal(out, &v); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return v
}

func TestNodeShimStreamPerCallSite(t *testing.T) {
	env := nodeEnv(t)
	dir := sitesDir(t)
	const k = "s/run/1/app"
	withKey := with(env, "DOPPEL_SEED="+k)
	ab := sitesRun(t, dir, withKey, "abab")
	ba := sitesRun(t, dir, withKey, "baba")
	if !reflect.DeepEqual(ab, ba) {
		t.Fatalf("the app drew %q with its work first and %q with the library's first", ab, ba)
	}
	uuids := streamDraws(t, env, dir, k+"/request/1#app.cjs", "uuid", "uuid", "uuid", "uuid")
	if !reflect.DeepEqual(ab, uuids) {
		t.Errorf("the app drew %q, want %q, the stream %s/request/1#app.cjs", ab, uuids, k)
	}

	for _, streams := range []string{"request", "process"} {
		env := with(withKey, "DOPPEL_STREAMS="+streams)
		if a, b := sitesRun(t, dir, env, "abab"), sitesRun(t, dir, env, "baba"); reflect.DeepEqual(a, b) {
			t.Errorf("with streams %q the order should change the app's values, got %q both times", streams, a)
		}
	}
}

func with(base []string, kv ...string) []string {
	return append(append([]string(nil), base...), kv...)
}

func runIn(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("node", args...)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestNodeShimCallSiteNames(t *testing.T) {
	env := nodeEnv(t)
	root := t.TempDir()
	const k = "s/run/1/app"
	withKey := with(env, "DOPPEL_SEED="+k)
	write := func(name, body string) {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const draw = `console.log(require("node:crypto").randomUUID());`
	write("lib.cjs", requestsLib)
	write(filepath.Join("shared", "linked", "package.json"), "\ufeff"+`{"name": "linkedlib"}`)
	write(filepath.Join("shared", "linked", "index.js"), draw)
	write(filepath.Join("a", "linkedlib", "index.js"), draw)
	write(filepath.Join("b", "c", "x"), "")
	write("package.json", `{"name": "home"}`)
	for _, copy := range []string{"one", "two"} {
		write(filepath.Join(copy, "app", "x"), "")
		write(filepath.Join(copy, "shared", "ids.cjs"), draw)
	}
	expect := func(what, dir, file, key string) {
		t.Helper()
		if got, want := runIn(t, dir, withKey, file), streamDraws(t, env, root, key, "uuid")[0]; got != want {
			t.Errorf("%s drew %s, want %s from %s", what, got, want, key)
		}
	}
	linked := filepath.Join(root, "shared", "linked", "index.js")
	expect("the linked package from a", filepath.Join(root, "a"), linked, k+"#node_modules/linkedlib/index.js")
	expect("the linked package from b/c", filepath.Join(root, "b", "c"), linked, k+"#node_modules/linkedlib/index.js")
	expect("the app's linkedlib/index.js", filepath.Join(root, "a"), filepath.Join("linkedlib", "index.js"), k+"#linkedlib/index.js")
	for _, copy := range []string{"one", "two"} {
		expect("the sibling folder in copy "+copy, filepath.Join(root, copy, "app"), filepath.Join("..", "shared", "ids.cjs"), k+"#../shared/ids.cjs")
	}

	evalWant := streamDraws(t, env, root, k+"#[eval]", "uuid")[0]
	if got := runIn(t, filepath.Join(root, "a"), withKey, "-e", `process.chdir(".."); console.log(require("node:crypto").randomUUID())`); got != evalWant {
		t.Errorf("code given as text drew %s after a chdir, want %s from %s#[eval]", got, evalWant, k)
	}

	frozenWant := streamDraws(t, env, root, k, "uuid")[0]
	if got := runIn(t, root, withKey, "-e", `Object.freeze(Error); console.log(require("node:crypto").randomUUID())`); got != frozenWant {
		t.Errorf("with Error frozen it drew %s, want %s from the unsplit stream %s", got, frozenWant, k)
	}
}

func TestNodeShimDirectDrawCallSites(t *testing.T) {
	env := nodeEnv(t)
	dir := sitesDir(t)
	const key = "s/run/1/app"
	const script = `
const assert = require("node:assert/strict");
const { randomUUID } = require("node:crypto");
const prepare = Error.prepareStackTrace = () => "custom";
Error.stackTraceLimit = 3;
const recur = eval("(function f(n) { return n ? f(n-1) : [String(Math.random()), randomUUID()]; })\n//# sourceURL=label.js");
const near = recur(19), far = recur(20);
const capture = Error.captureStackTrace;
const seen = [];
Error.captureStackTrace = (holder, skip) => {
  seen.push([skip.name, Error.stackTraceLimit]);
  capture(holder, skip);
};
const direct = [String(Math.random()), randomUUID()];
Error.captureStackTrace = capture;
assert.deepEqual(seen, [["callerSite", 5], ["callerSite", 5]]);
assert.equal(Error.prepareStackTrace, prepare);
assert.equal(Error.stackTraceLimit, 3);
console.log(JSON.stringify([...near, ...direct, ...far]));
`
	if err := os.WriteFile(filepath.Join(dir, "draws.cjs"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := json.Unmarshal([]byte(runIn(t, dir, with(env, "DOPPEL_SEED="+key), "draws.cjs")), &got); err != nil {
		t.Fatal(err)
	}
	want := streamDraws(t, env, dir, key+"#draws.cjs", "math", "uuid", "math", "uuid")
	want = append(want, streamDraws(t, env, dir, key, "math", "uuid")...)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("through eval and a patched capture hook: got %q, want %q", got, want)
	}
}

func TestNodeShimStreamsSettingReachesChildren(t *testing.T) {
	env := nodeEnv(t)
	dir := t.TempDir()
	const parent = `
const cp = require("node:child_process");
const { Worker } = require("node:worker_threads");
const env = Object.fromEntries(["NODE_OPTIONS", "PATH", "Path", "SystemRoot"].filter((k) => process.env[k] !== undefined).map((k) => [k, process.env[k]]));
const child = cp.execFileSync(process.execPath, ["-e", 'console.log(require("node:crypto").randomUUID())'], { env, encoding: "utf8" }).trim();
const w = new Worker('require("node:worker_threads").parentPort.postMessage(require("node:crypto").randomUUID())', { eval: true, env: { DOPPEL_SEED: process.env.DOPPEL_SEED, NODE_OPTIONS: process.env.NODE_OPTIONS } });
w.once("message", (m) => { console.log(JSON.stringify([child, m])); process.exit(0); });
`
	for name, body := range map[string]string{"parent.cjs": parent, "lib.cjs": requestsLib} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const k = "s/run/1/app"
	var got []string
	if err := json.Unmarshal([]byte(runIn(t, dir, with(env, "DOPPEL_SEED="+k, "DOPPEL_STREAMS=request"), "parent.cjs")), &got); err != nil {
		t.Fatal(err)
	}
	want := []string{streamDraws(t, env, dir, k+"/node.1", "uuid")[0], streamDraws(t, env, dir, k+"/w1", "uuid")[0]}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the child and the worker drew %q, want %q from their keys' unsplit streams", got, want)
	}
}
