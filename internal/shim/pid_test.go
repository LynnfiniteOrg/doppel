package shim

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

const pidProgram = `
const cp = require("node:child_process");
const os = require("node:os");
const path = require("node:path");
const { Worker, isMainThread, parentPort } = require("node:worker_threads");
const realPid = process[Symbol.for("doppel.pid")];

function report(who) {
  const r = { who, pid: process.pid, ppid: process.ppid, real: realPid, env: process.env.DOPPEL_INTERNAL_PARENT_PID ?? null };
  const tryIt = (name, f) => { try { r[name] = f(); } catch (e) { r[name] = "error " + (e.code ?? e.message); } };
  tryIt("kill", () => process.kill(process.pid, 0));
  tryIt("rawKill", () => process._kill(process.pid, 0) === 0); // an errno
  tryIt("killParent", () => process.kill(process.ppid, 0));
  tryIt("getPriority", () => os.getPriority(process.pid) === os.getPriority());
  tryIt("setPriority", () => { os.setPriority(process.pid, os.getPriority()); return true; });
  tryIt("setOwnPriority", () => { os.setPriority(os.getPriority()); return true; });
  if (process.platform !== "win32") tryIt("killGroup", () => process.kill(-process.pid, 0) || "no group");
  return r;
}

const who = process.argv[2];
if (!isMainThread) {
  parentPort.postMessage(report("worker"));
} else if (who) {
  console.log(JSON.stringify(report(who)));
} else {
  const out = [report("parent")];
  const node = process.execPath, me = __filename;
  out.push(JSON.parse(cp.execFileSync(node, [me, "child"], { encoding: "utf8" })));
  const shell = process.platform === "win32"
    ? cp.spawnSync("cmd.exe", ["/d", "/s", "/c", '""' + node + '" "' + me + '" grandchild & rem"'], { windowsVerbatimArguments: true, encoding: "utf8" })
    : cp.spawnSync("sh", ["-c", '"' + node + '" "' + me + '" grandchild; true'], { encoding: "utf8" });
  out.push(JSON.parse(shell.stdout));
  out.push(JSON.parse(cp.execFileSync(node, [path.join(__dirname, "pid.mjs")], { encoding: "utf8" })));
  // A running child's pid, as its parent sees it, is its real pid, and signals reach it.
  const child = cp.spawn(node, ["-e", "setTimeout(() => {}, 30000)"]);
  const alive = process.kill(child.pid, 0);
  child.kill();
  child.once("exit", () => {
    out.push({ who: "childPid", pid: child.pid, alive });
    const w = new Worker(__filename);
    w.once("message", (m) => { out.push(m); console.log(JSON.stringify(out)); });
  });
}
`

const pidESM = `
import { pid, ppid, kill } from "node:process";
import { getPriority } from "node:os";
console.log(JSON.stringify({ who: "esm", pid, ppid, kill: kill(pid, 0), getPriority: getPriority(pid) === getPriority() }));
`

type pidReport struct {
	Who         string `json:"who"`
	PID         int    `json:"pid"`
	PPID        int    `json:"ppid"`
	Real        int    `json:"real"`
	Env         any    `json:"env"`
	Kill        any    `json:"kill"`
	RawKill     any    `json:"rawKill"`
	KillParent  any    `json:"killParent"`
	GetPriority any    `json:"getPriority"`
	SetPriority any    `json:"setPriority"`
	SetOwn      any    `json:"setOwnPriority"`
	KillGroup   any    `json:"killGroup"`
	Alive       any    `json:"alive"`
}

func TestNodeShimFixedPID(t *testing.T) {
	env := nodeEnv(t)
	dir := t.TempDir()
	for name, body := range map[string]string{"pid.cjs": pidProgram, "pid.mjs": pidESM} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(seed string) map[string]pidReport {
		t.Helper()
		cmd := exec.Command("node", "pid.cjs")
		cmd.Dir = dir
		cmd.Env = append(env, "DOPPEL_SEED="+seed)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		var reports []pidReport
		if err := json.Unmarshal(out, &reports); err != nil {
			t.Fatalf("bad output: %s", out)
		}
		m := map[string]pidReport{}
		for _, r := range reports {
			m[r.Who] = r
		}
		return m
	}
	a, b := run("s/run/1/app"), run("s/run/1/app")
	parent, child, grandchild, esm, worker := a["parent"], a["child"], a["grandchild"], a["esm"], a["worker"]

	for _, who := range []string{"parent", "child", "grandchild", "esm", "worker"} {
		r := a[who]
		if r.PID != b[who].PID {
			t.Errorf("%s: pid %d, then %d: it should be the same in every run", who, r.PID, b[who].PID)
		}
		if !impossiblePID(r.PID) {
			t.Errorf("%s: pid %d is one a real process could have", who, r.PID)
		}
		for name, v := range map[string]any{"kill": r.Kill, "rawKill": r.RawKill, "killParent": r.KillParent, "getPriority": r.GetPriority, "setPriority": r.SetPriority, "setOwnPriority": r.SetOwn} {
			if who == "esm" && name != "kill" && name != "getPriority" {
				continue
			}
			if v != true {
				t.Errorf("%s: %s gave %v", who, name, v)
			}
		}
		if r.KillGroup != nil && r.KillGroup != true && r.KillGroup != "error EPERM" && r.KillGroup != "error ESRCH" {
			t.Errorf("%s: kill(-pid) gave %v", who, r.KillGroup)
		}
		if r.Env != nil {
			t.Errorf("%s sees the parent's pids in its environment: %v", who, r.Env)
		}
	}
	if parent.PID == child.PID || child.PID == grandchild.PID || parent.PID == esm.PID {
		t.Errorf("programs should have their own pids: %d %d %d %d", parent.PID, child.PID, grandchild.PID, esm.PID)
	}
	if want := run("s/run/2/app")["parent"].PID; want == parent.PID {
		t.Errorf("another key should give another pid, got %d for both", want)
	}
	if worker.PID != parent.PID || worker.PPID != parent.PPID {
		t.Errorf("a worker should present its process's pids: %+v, %+v", worker, parent)
	}
	if child.PPID != parent.PID || esm.PPID != parent.PID {
		t.Errorf("a child's ppid should be its parent's fixed pid %d: %d %d", parent.PID, child.PPID, esm.PPID)
	}
	if grandchild.PPID == parent.PID {
		t.Errorf("a program a shell started should see the shell's pid, not %d", grandchild.PPID)
	}
	if parent.Real <= 0 || worker.Real != parent.Real {
		t.Errorf("real pid: %d, in the worker %d", parent.Real, worker.Real)
	}
	if cp := a["childPid"]; cp.Alive != true || cp.PID <= 0 {
		t.Errorf("a running child's pid should be real and reachable: %+v", cp)
	}
	cmd := exec.Command("node", "-e", "console.log(process.pid)")
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := strconv.Atoi(strings.TrimSpace(string(out))); n != cmd.Process.Pid {
		t.Errorf("without a seed process.pid should be real: %s, want %d", out, cmd.Process.Pid)
	}
}

func impossiblePID(pid int) bool { return pid > 4194304 && pid%4 != 0 && pid < 1<<31 }

func TestNodeShimPIDIsNoRealProcess(t *testing.T) {
	env := nodeEnv(t)
	seen := map[int]string{}
	for _, key := range []string{"s/snapshot/app", "s/run/1/app", "s/run/2/app", "s/run/1/app/node.1", "s/setup/0"} {
		cmd := exec.Command("node", "-e", "console.log(process.pid)")
		cmd.Env = append(env, "DOPPEL_SEED="+key)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
		if err != nil {
			t.Fatalf("%s: %q", key, out)
		}
		if !impossiblePID(pid) {
			t.Errorf("%s: pid %d is one a real process could have", key, pid)
		}
		if other, ok := seen[pid]; ok {
			t.Errorf("%s and %s present the same pid %d", key, other, pid)
		}
		seen[pid] = key
		if p, err := os.FindProcess(pid); err == nil {
			if err := p.Signal(syscall.Signal(0)); err == nil {
				t.Errorf("%s: pid %d reached a real process", key, pid)
			}
		}
	}
}
