package shim

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const streamsParent = `
const cp = require("node:child_process");
const cluster = require("node:cluster");
const util = require("node:util");
const path = require("node:path");
const { Worker } = require("node:worker_threads");
const node = process.execPath, me = __filename;
const line = (who) => JSON.stringify({ who, key: process.env.DOPPEL_SEED ?? null, uuid: require("node:crypto").randomUUID() });
const quoted = (...a) => a.map((x) => '"' + x + '"').join(" ");
const collect = (child) => new Promise((resolve, reject) => {
  let s = "";
  child.stdout.on("data", (d) => (s += d));
  child.on("error", reject);
  child.on("close", () => resolve(s));
});

async function main() {
  const out = [line("parent")];
  const text = (s) => out.push(...String(s).trim().split(/\r?\n/));
  text(cp.spawnSync(node, [me, "spawnSync"], { encoding: "utf8" }).stdout);
  text(cp.execFileSync(node, [me, "execFileSync"], { encoding: "utf8" }));
  text(cp.execSync(quoted(node, me) + " execSync", { encoding: "utf8" }));
  text(await new Promise((res, rej) => cp.exec(quoted(node, me) + " exec", (e, so) => (e ? rej(e) : res(so)))));
  text(await new Promise((res, rej) => cp.execFile(node, [me, "execFile"], (e, so) => (e ? rej(e) : res(so)))));
  text((await util.promisify(cp.execFile)(node, [me, "promisifiedExecFile"])).stdout);
  text((await util.promisify(cp.exec)(quoted(node, me) + " promisifiedExec")).stdout);
  text(await collect(cp.spawn(node, [me, "spawn"])));
  text(await collect(cp.fork(me, ["fork"], { silent: true })));
  text(cp.spawnSync(quoted(node, me) + " shellTrue", { shell: true, encoding: "utf8" }).stdout);
  text(process.platform === "win32"
    ? cp.spawnSync("cmd.exe", ["/d", "/s", "/c", '"' + quoted(node, me) + ' throughShell"'], { windowsVerbatimArguments: true, encoding: "utf8" }).stdout
    : cp.spawnSync("sh", ["-c", quoted(node, me) + " throughShell"], { encoding: "utf8" }).stdout);
  cluster.setupPrimary({ exec: me, args: ["cluster"], silent: true });
  text(await collect(cluster.fork().process));
  text(cp.execFileSync(node, [path.join(__dirname, "esm.mjs")], { encoding: "utf8" }));
  text(cp.execFileSync(node, [me, "chosen"], { env: { ...process.env, DOPPEL_SEED: "mine" }, encoding: "utf8" }));
  const bare = Object.fromEntries(Object.entries(process.env).filter(([k]) => k !== "DOPPEL_SEED"));
  text(cp.execFileSync(node, [me, "bareEnv"], { env: bare, encoding: "utf8" }));
  const w = new Worker(path.join(__dirname, "worker.cjs"), { workerData: { name: "worker", me, nested: true } });
  out.push(...(await new Promise((res) => w.once("message", res))));
  if (process.env.TEST_NPM) text(cp.execSync("npm run --silent child", { cwd: __dirname, encoding: "utf8" }));
  console.log(out.join("\n"));
}

if (cluster.isWorker) process.stdout.write(line("cluster") + "\n", () => process.exit(0));
else if (process.argv[2]) console.log(line(process.argv[2]));
else main();
`

const streamsWorker = `
const { parentPort, Worker, workerData } = require("node:worker_threads");
const cp = require("node:child_process");
const line = (who) => JSON.stringify({ who, key: process.env.DOPPEL_SEED ?? null, uuid: require("node:crypto").randomUUID() });
const lines = [line(workerData.name)];
if (workerData.nested) {
  lines.push(cp.execFileSync(process.execPath, [workerData.me, "workerChild"], { encoding: "utf8" }).trim());
  const w = new Worker(__filename, { workerData: { name: "nestedWorker", me: workerData.me } });
  w.once("message", (m) => parentPort.postMessage([...lines, ...m]));
} else {
  parentPort.postMessage(lines);
}
`

const streamsESM = `
import { execFileSync } from "node:child_process";
import { randomUUID } from "node:crypto";
import { fileURLToPath } from "node:url";
import path from "node:path";
const me = path.join(path.dirname(fileURLToPath(import.meta.url)), "parent.cjs");
console.log(JSON.stringify({ who: "esm", key: process.env.DOPPEL_SEED, uuid: randomUUID() }));
process.stdout.write(execFileSync(process.execPath, [me, "esmChild"], { encoding: "utf8" }));
`

type streamLine struct {
	Who  string  `json:"who"`
	Key  *string `json:"key"`
	UUID string  `json:"uuid"`
}

func nodeEnv(t *testing.T, extra ...string) []string {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	opts, err := NodeOptions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "DOPPEL_") && !strings.HasPrefix(strings.ToUpper(kv), "NODE_OPTIONS=") {
			env = append(env, kv)
		}
	}
	return append(env, append([]string{"NODE_OPTIONS=" + opts}, extra...)...)
}

func firstUUID(t *testing.T, env []string, key string) string {
	t.Helper()
	cmd := exec.Command("node", "-e", `console.log(require("node:crypto").randomUUID())`)
	cmd.Env = append(env, "DOPPEL_SEED="+key, "DOPPEL_STREAMS=process")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestNodeShimStreamPerProgram(t *testing.T) {
	env := nodeEnv(t, "npm_config_update_notifier=false")
	dir := t.TempDir()
	files := map[string]string{
		"parent.cjs":   streamsParent,
		"worker.cjs":   streamsWorker,
		"esm.mjs":      streamsESM,
		"package.json": `{"name":"streams","private":true,"scripts":{"child":"node parent.cjs npm"}}`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_, npmErr := exec.LookPath("npm")
	if npmErr == nil {
		env = append(env, "TEST_NPM=1")
	}
	run := func() []streamLine {
		cmd := exec.Command("node", "parent.cjs")
		cmd.Dir = dir
		cmd.Env = append(env, "DOPPEL_SEED=s/run/1/app")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		var lines []streamLine
		for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			var s streamLine
			if err := json.Unmarshal([]byte(strings.TrimSpace(l)), &s); err != nil {
				t.Fatalf("bad line %q in:\n%s", l, out)
			}
			lines = append(lines, s)
		}
		return lines
	}
	a, b := run(), run()
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	if string(ja) != string(jb) {
		t.Fatalf("two runs of the same programs should draw the same values:\n%s\n%s", ja, jb)
	}

	sh := "sh"
	if runtime.GOOS == "windows" {
		sh = "cmd"
	}
	const k = "s/run/1/app"
	want := []struct{ who, key, env string }{
		{"parent", k, k},
		{"spawnSync", k + "/node.1", ""},
		{"execFileSync", k + "/node.2", ""},
		{"execSync", k + "/" + sh + ".1", ""},
		{"exec", k + "/" + sh + ".2", ""},
		{"execFile", k + "/node.3", ""},
		{"promisifiedExecFile", k + "/node.4", ""},
		{"promisifiedExec", k + "/" + sh + ".3", ""},
		{"spawn", k + "/node.5", ""},
		{"fork", k + "/node.6", ""},
		{"shellTrue", k + "/" + sh + ".4", ""},
		{"throughShell", k + "/" + sh + ".5", ""},
		{"cluster", k + "/node.7", ""},
		{"esm", k + "/node.8", ""},
		{"esmChild", k + "/node.8/node.1", ""},
		{"chosen", "mine", ""},
		{"bareEnv", k + "/node.10", ""},
		{"worker", k + "/w1", k},
		{"workerChild", k + "/w1/node.1", ""},
		{"nestedWorker", k + "/w2", k},
	}
	if npmErr == nil {
		want = append(want, struct{ who, key, env string }{"npm", "", ""})
	}
	if len(a) != len(want) {
		t.Fatalf("want %d lines, got %d: %s", len(want), len(a), ja)
	}
	seen := map[string]string{}
	for i, w := range want {
		got := a[i]
		if got.Who != w.who {
			t.Fatalf("line %d is %q, want %q: %s", i, got.Who, w.who, ja)
		}
		if got.Key == nil {
			t.Fatalf("%s has no DOPPEL_SEED", w.who)
		}
		key, sees := w.key, w.env
		if w.who == "npm" {
			key = *got.Key
			t.Logf("npm run's script drew with the key %s", key)
			if !strings.HasPrefix(key, k+"/"+sh+".6/") || strings.Count(key, "/") != strings.Count(k, "/")+2 {
				t.Errorf("npm's script got the key %q, want %s/%s.6/<shell>.1", key, k, sh)
			}
		}
		if sees == "" {
			sees = key
		}
		if *got.Key != sees {
			t.Errorf("%s sees DOPPEL_SEED %q, want %q", w.who, *got.Key, sees)
		}
		site := "parent.cjs"
		switch w.who {
		case "esm":
			site = "esm.mjs"
		case "worker", "nestedWorker":
			site = "worker.cjs"
		}
		if u := firstUUID(t, env, key+"#"+site); got.UUID != u {
			t.Errorf("%s drew %s, want %s, the first value of the stream %q", w.who, got.UUID, u, key+"#"+site)
		}
		if other, dup := seen[got.UUID]; dup {
			t.Errorf("%s and %s drew the same UUID %s", other, w.who, got.UUID)
		}
		seen[got.UUID] = w.who
	}
}
