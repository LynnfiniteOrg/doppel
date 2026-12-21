"""Compare what two builds add to each scenario request.

The app is a Node server that answers from memory, so a request costs little beyond what doppel
does around it: the wait for the app to be idle, the recording proxy and the recorded call. Each
build checks a scenario of one request and a scenario of many on fresh forks; the difference in
the scenario phase, divided by the extra requests, is the cost of one request.
"""

import argparse
import json
import statistics
import subprocess
import sys
import tempfile
from pathlib import Path

APP = """
const http = require("node:http");
let n = 0;
http.createServer((req, res) => {
  if (req.url === "/health") return res.end("ok");
  let size = 0;
  req.on("data", (d) => (size += d.length));
  req.on("end", () => {
    const body = JSON.stringify({ n: ++n, size });
    res.writeHead(200, { "content-type": "application/json", "content-length": Buffer.byteLength(body) });
    res.end(body);
  });
}).listen(Number(process.env.PORT), "127.0.0.1");
"""

SCENARIO = """
const http = require("node:http");
const base = process.env.APP_URL, total = Number(process.argv[2]);
const call = (i) => new Promise((resolve, reject) => {
  http.request(base + "/hit", { method: "POST", headers: { "content-type": "application/json" } }, (res) => {
    let raw = "";
    res.on("data", (d) => (raw += d));
    res.on("end", () => resolve(JSON.parse(raw)));
  }).on("error", reject).end(JSON.stringify({ i }));
});
(async () => {
  let last;
  for (let i = 0; i < total; i++) last = await call(i);
  if (last.n !== total) throw new Error(`expected ${total} requests, the app counted ${last.n}`);
  console.log(`verified ${total}`);
})();
"""

SEED = "import os, sqlite3; db = sqlite3.connect(os.environ['DB']); db.execute('CREATE TABLE notes(id INTEGER PRIMARY KEY)'); db.commit()"


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def project(folder, sizes):
    folder.mkdir()
    (folder / "app.cjs").write_text(APP, encoding="utf-8")
    (folder / "scenario.cjs").write_text(SCENARIO, encoding="utf-8")
    config = {
        "name": "requests",
        "state": {"type": "sqlite", "databases": ["app.db"]},
        "env": {"DB": "${DOPPEL_SQLITE_PATH}"},
        "snapshot": {"setup": [[sys.executable, "-c", SEED]], "inputs": ["*.cjs"]},
        "app": {"command": ["node", "app.cjs"], "env": {"PORT": "${DOPPEL_PORT}"},
                "ready": {"path": "/health", "timeout": "15s"}},
        "scenarios": {f"n{n}": {"start_early": True, "command": ["node", "scenario.cjs", str(n)],
                                "env": {"APP_URL": "${DOPPEL_APP_URL}"}} for n in sizes},
        "clock": "2026-01-05T09:00:00Z", "seed": "doppel-requests",
    }
    (folder / "doppel.json").write_text(json.dumps(config), encoding="utf-8")
    return folder


class Trial:
    def __init__(self, name, binary, folder, store, sizes):
        self.name = name
        self.binary = binary.resolve(strict=True)
        self.folder = folder
        self.store = store
        self.samples = {n: [] for n in sizes}

    def invoke(self, *args):
        result = subprocess.run([self.binary, *args, "--store", self.store, "--json"], cwd=self.folder,
                                stdout=subprocess.PIPE, check=True)
        return json.loads(result.stdout)

    def measure(self, n, keep):
        result = self.invoke("check", "--code", ".", "--scenario", f"n{n}", "--control=off")
        require(not result["changed"] and result["diff"]["equal"] and not result.get("stale"), "the check found a change")
        observed = {}
        for side in ("base", "branch"):
            arm = result[side]
            require(arm["ok"] and arm["output"].strip() == f"verified {n}", f"{side} failed")
            require(arm["calls"] == {"app": n} and not arm["stray_requests"], f"{side} recorded {arm['calls']}")
            require(not arm.get("warnings"), f"{side} warned: {arm.get('warnings')}")
            observed[side] = {"calls": arm["calls"], "coverage": arm["coverage"], "output": arm["output"]}
        if keep:
            self.samples[n].append(statistics.mean(result[side]["cost"]["timings"]["scenario_ms"] for side in ("base", "branch")))
        return observed


def summary(values):
    return {"median_ms": statistics.median(values), "min_ms": min(values), "max_ms": max(values), "samples": values}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("before", type=Path, help="path to the doppel binary")
    parser.add_argument("after", type=Path, help="path to the doppel binary")
    parser.add_argument("--requests", type=int, default=1024, help="requests in the long scenario")
    parser.add_argument("--iterations", type=int, default=7, help="measured pairs, after one warmup pair")
    args = parser.parse_args()
    if args.requests < 2 or args.iterations < 1:
        parser.error("use at least two requests and one iteration")
    sizes = (1, args.requests)
    with tempfile.TemporaryDirectory(prefix="doppel-requests-") as tmp:
        root = Path(tmp).resolve()
        folder = project(root / "app", sizes)
        trials = [Trial(name, getattr(args, name), folder, root / ("store-" + name), sizes) for name in ("before", "after")]
        for trial in trials:
            trial.invoke("snapshot", "base")
        reference = {}
        for i in range(args.iterations + 1):
            for trial in (trials if i % 2 == 0 else reversed(trials)):
                for n in sizes:
                    observed = trial.measure(n, keep=i > 0)
                    require(reference.setdefault(n, observed) == observed, f"calls, coverage or output changed with {n} requests")
        report = {"requests": args.requests, "iterations": args.iterations}
        for trial in trials:
            one, many = trial.samples[1], trial.samples[args.requests]
            report[trial.name] = {
                "one_request": summary(one), "many_requests": summary(many),
                "per_request_us": round(1000 * (statistics.median(many) - statistics.median(one)) / (args.requests - 1), 1),
            }
        before, after = (trial.samples[args.requests] for trial in trials)
        report["pairs_won_by_after"] = sum(a < b for b, a in zip(before, after))
        report["reduction_percent"] = round(100 * (1 - report["after"]["per_request_us"] / report["before"]["per_request_us"]), 2)
        print(json.dumps(report, indent=2))


if __name__ == "__main__":
    main()
