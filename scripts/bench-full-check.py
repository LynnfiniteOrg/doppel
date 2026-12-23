"""Compare complete, fresh checks across two builds and their example checkouts."""

import argparse
import hashlib
import json
import shutil
import statistics
import subprocess
import tempfile
import time
from contextlib import ExitStack
from pathlib import Path


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


class Trial:
    def __init__(self, name, binary, project, config, store, pool):
        self.name = name
        self.binary = binary.resolve(strict=True)
        self.project = project.resolve(strict=True)
        self.config = config
        self.store = store
        self.pool = pool
        self.samples = []
        self.forks = set()
        self.preparation = {}

    def invoke(self, *args):
        command = [self.binary, *args, "--config", self.config, "--store", self.store, "--json"]
        start = time.perf_counter_ns()
        result = subprocess.run(command, cwd=self.project, stdout=subprocess.PIPE, check=True)
        wall = (time.perf_counter_ns() - start) / 1e6
        return json.loads(result.stdout), round(wall, 3)

    def snapshot(self):
        result, wall = self.invoke("snapshot", "base")
        self.preparation = {"snapshot_ms": wall, "snapshot_bytes": result.get("disk_bytes")}

    def measure(self, scenario, parallel, reference, cold_node_cache=False, control="off"):
        args = ["check", "--code", ".", "--scenario", scenario, f"--control={control}"]
        if cold_node_cache:
            shutil.rmtree(self.store / "shims" / "node-cache", ignore_errors=True)
        if parallel:
            args += ["--parallel", str(parallel)]
        prep = 0
        if self.pool:
            ready, prep = self.invoke("pool", "warm", "--snapshot", "base", "--size", str(self.pool))
            require(ready["ready"] >= self.pool, "pool did not fill")
        result, wall = self.invoke(*args)
        require(not result["snapshot_built"] and not result["stale"], "unexpected snapshot change")
        require(result["scenarios"] and not result["kept"] and not result["changed"], "unexpected check result")
        cost = result["cost"]
        sides = ("base", "branch", "control") if control == "always" else ("base", "branch")
        still = sum(2 for item in result["scenarios"] if (item.get("still_clock") or {}).get("compared"))
        expected = len(result["scenarios"]) * len(sides) + still
        require(cost["forks_created"] == expected, "unexpected fork count")
        require(cost.get("pooled_forks", 0) == self.pool, "unexpected pool usage")
        require(self.pool in (0, expected), f"set --{self.name}-pool to {expected} forks")
        observed = {}
        for item in result["scenarios"]:
            require(item["diff"]["equal"] and not item["changed"], f"changed scenario {item['name']}")
            for side in sides:
                arm = item[side]
                label = f"{item['name']}/{side}"
                require(arm["ok"] and not arm["exit_code"] and not arm["stale"], f"failed {label}")
                require(not arm["stray_requests"] and not arm["blocked_hosts"], f"unexpected traffic on {label}")
                fork = arm["fork"]
                require(arm["run"] == 1 and fork not in self.forks, f"reused fork on {label}")
                require(not (self.store / "forks" / fork).exists(), f"fork retained on {label}")
                self.forks.add(fork)
                observed[label] = {k: arm[k] for k in ("calls", "coverage", "output")}
                if reference is not None:
                    require(observed[label] == reference.get(label), f"calls, coverage or output changed on {label}")
        if reference is not None:
            require(observed.keys() == reference.keys(), "scenario selection changed")
        self.samples.append({"wall_ms": wall, "pool_prep_ms": prep, "forks": expected})
        return observed

    def report(self):
        samples = self.samples[1:]
        return {
            "binary_sha256": hashlib.sha256(self.binary.read_bytes()).hexdigest(),
            "preparation": self.preparation,
            "warmup": self.samples[0],
            "median_ms": statistics.median(s["wall_ms"] for s in samples),
            "median_pool_prep_ms": statistics.median(s["pool_prep_ms"] for s in samples),
            "median_with_prep_ms": statistics.median(s["wall_ms"] + s["pool_prep_ms"] for s in samples),
            "samples": samples,
        }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("before", "after"):
        parser.add_argument(name, type=Path, help="path to the doppel binary")
        parser.add_argument(f"--{name}-project", type=Path, required=True)
        parser.add_argument(f"--{name}-store-parent", type=Path)
        parser.add_argument(f"--{name}-pool", type=int, default=0, help="refill fresh forks before timing")
    parser.add_argument("--config", default="doppel.json")
    parser.add_argument("--scenario", default="all")
    parser.add_argument("--iterations", type=int, default=5)
    parser.add_argument("--control", choices=("off", "always"), default="off")
    parser.add_argument("--parallel", type=int)
    parser.add_argument("--cold-node-cache", action="store_true", help="empty each store's Node compile cache before every check")
    args = parser.parse_args()
    if args.iterations < 1 or min(args.before_pool, args.after_pool) < 0 or (args.parallel is not None and args.parallel < 1):
        parser.error("use positive iterations and parallelism, with a nonnegative pool size")
    with ExitStack() as stack:
        trials = []
        for name in ("before", "after"):
            parent = getattr(args, name + "_store_parent")
            store = stack.enter_context(tempfile.TemporaryDirectory(prefix="doppel-bench-", dir=parent))
            trial = Trial(name, getattr(args, name), getattr(args, name + "_project"), args.config,
                          Path(store).resolve(), getattr(args, name + "_pool"))
            trial.snapshot()
            trials.append(trial)
        reference = None
        for i in range(args.iterations + 1):
            for trial in (trials if i % 2 == 0 else reversed(trials)):
                observed = trial.measure(args.scenario, args.parallel, reference, args.cold_node_cache, args.control)
                if reference is None:
                    reference = observed
        report = {trial.name: trial.report() for trial in trials}
        report["scenario"] = args.scenario
        report["control"] = args.control
        report["calls"] = {name: value["calls"] for name, value in reference.items()}
        report["reduction_percent"] = round(100 * (1 - report["after"]["median_ms"] / report["before"]["median_ms"]), 2)
        report["reduction_with_prep_percent"] = round(
            100 * (1 - report["after"]["median_with_prep_ms"] / report["before"]["median_with_prep_ms"]), 2
        )
        print(json.dumps(report, indent=2))


if __name__ == "__main__":
    main()
