"""Time end-to-end Doppel comparisons against synthetic SQLite applications."""

import argparse
import hashlib
import importlib
import json
import os
import platform
import shutil
import sqlite3
import statistics
import subprocess
import sys
import tempfile
import time
from collections import Counter
from datetime import datetime, timezone
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent
APPS = {"notes": "light", "links": "light", "warehouse": "medium", "library": "medium",
        "ledger": "large", "tickets": "large"}
ROWS = {"light": 100, "medium": 10_000, "large": 200_000}
TARGET = {"light": 500, "medium": 3000, "large": 7000}
SIZES = {2: "small", 8: "medium", 32: "large"}


def fixture(folder, name):
    cases = importlib.import_module("apps." + name).cases
    path = folder / name
    path.mkdir()
    shutil.copyfile(HERE / "runtime.py", path / "runtime.py")
    shutil.copyfile(HERE / "apps" / (name + ".py"), path / "app.py")
    python = "python" if os.name == "nt" else "python3"
    cmd = [python, "runtime.py"]
    config = {
        "name": name,
        "state": {"type": "sqlite", "databases": ["app.db"]},
        "env": {"DB": "${DOPPEL_SQLITE_PATH}"},
        "snapshot": {"setup": [cmd + ["seed", str(ROWS[APPS[name]])]], "inputs": ["*.py"]},
        "app": {"host": name + ".doppel.test", "command": cmd + ["serve"],
                "env": {"PORT": "${DOPPEL_PORT}"}, "ready": {"path": "/health", "timeout": "15s"}},
        "scenarios": {key: {"command": cmd + ["exercise", key],
                            "env": {"APP_URL": "${DOPPEL_APP_URL}"}} for key in cases},
        "clock": "2026-01-05T09:00:00Z", "seed": "doppel-bench",
    }
    (path / "doppel.json").write_text(json.dumps(config), encoding="utf-8")
    return path, cases


def cli(binary, path, store, args, expected=0, *, timeout=120):
    start = time.perf_counter()
    result = subprocess.run([binary, *args, "--store", store, "--json"], cwd=path,
                            capture_output=True, text=True, timeout=timeout)
    elapsed = round((time.perf_counter() - start) * 1000, 2)
    if result.returncode != expected:
        raise RuntimeError(f"{path.name} {args} exit {result.returncode}, expected {expected}")
    return elapsed, json.loads(result.stdout)


def validate(data, name, steps, changed=False):
    if data["changed"] is not changed or data.get("snapshot_built") or data.get("stale") is not False:
        raise ValueError(f"{name}: unexpected verdict or snapshot state")
    expected = Counter("/" + step[0] for step in steps)
    for side in ("base", "branch"):
        run = data[side]
        if (not run["ok"] or run["exit_code"] != 0 or run["scenario"] != name
                or run["output"].strip() != f"verified {name} {len(steps)}"):
            raise ValueError(f"{name}: {side} failed or incomplete")
        coverage = run["coverage"]
        observed = Counter()
        for endpoint in coverage["endpoints"]:
            if endpoint["method"] == "POST" and endpoint["statuses"] == [200]:
                observed[endpoint["path"]] += endpoint["count"]
        if coverage.get("incomplete") or not coverage["tables_observed"] or observed != expected:
            raise ValueError(f"{name}: {side} endpoint mismatch {observed}")
        inserts = sum(t["inserts"] for t in coverage["tables"] or [] if t["name"] == "audit")
        if inserts != (0 if changed and side == "branch" else len(steps)):
            raise ValueError(f"{name}: {side} audit count {inserts}")


def measure(binary, path, store, scenario, steps, candidate):
    changed = path != candidate
    elapsed, data = cli(binary, path, store, ["check", "--code", candidate,
                        "--scenario", scenario, "--control=auto"], int(changed))
    validate(data, scenario, steps, changed)
    return {"wall_ms": elapsed, **data["cost"]["timings"]}


def sample(rows, iterations, run):
    # Rotate the starting case to spread effects of drift across scenarios.
    for index in range(iterations):
        offset = index % len(rows)
        for row in rows[offset:] + rows[:offset]:
            row["samples"].append(run(row["scenario"]))
    for row in rows:
        row["median_ms"] = statistics.median(s["wall_ms"] for s in row["samples"])


def benchmark(binary, iterations):
    results = []
    for name, tier in APPS.items():
        with tempfile.TemporaryDirectory(prefix="doppel-bench-") as tmp:
            root = Path(tmp)
            path, cases = fixture(root, name)
            store = root / "store"
            setup, snapshot = cli(binary, path, store, ["snapshot", "base"])
            altered = shutil.copytree(path, root / "changed")
            (altered / "omit-audit").touch()
            rows = []
            for scenario, steps in cases.items():
                first = measure(binary, path, store, scenario, steps, path)
                rows.append({"scenario": scenario, "size": SIZES[len(steps)], "requests": len(steps),
                             "first": first, "samples": []})
            sample(rows, iterations, lambda name: measure(binary, path, store, name, cases[name], path))
            first_case = next(iter(cases))
            measure(binary, path, store, first_case, cases[first_case], altered)
            results.append({"app": name, "tier": tier, "seed_count": ROWS[tier],
                            "snapshot_ms": setup, "snapshot_bytes": snapshot["disk_bytes"],
                            "target_ms": TARGET[tier], "audit_regression_detected": True, "scenarios": rows})
            print(f"Verified {name} ({len(rows)} scenarios and a planted regression)", file=sys.stderr)
    return results


def metadata(binary, storage):
    inputs = hashlib.sha256()
    for path in sorted(HERE.glob("**/*.py")):
        if path.name.startswith("test_") or path.name in ("applications.py", "booking_pairs.py"):
            continue
        inputs.update(path.relative_to(HERE).as_posix().encode())
        inputs.update(path.read_bytes().replace(b"\r\n", b"\n"))
    cpu = platform.processor()
    if platform.system() == "Linux" and Path("/proc/cpuinfo").exists():
        cpu = next((line.partition(":")[2].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
                    if line.startswith("model name")), cpu)
    revision = subprocess.run(["git", "rev-parse", "HEAD"], cwd=ROOT, capture_output=True, text=True)
    return {
        "schema": 1, "suite": inputs.hexdigest(), "commit": revision.stdout.strip() or None,
        "binary_sha256": hashlib.sha256(binary.read_bytes()).hexdigest(),
        "started_at": datetime.now(timezone.utc).isoformat(),
        "environment": {"storage": storage, "clone": os.getenv("DOPPEL_CLONE", "auto"),
                        "os": platform.system(), "arch": platform.machine(),
                        "cpu": cpu, "cpu_count": os.cpu_count(), "python": platform.python_version(),
                        "sqlite": sqlite3.sqlite_version, "runner": os.getenv("ImageOS", "local")},
    }


def compare(current, previous):
    if not previous:
        return {}, "No previous report"
    for field in ("schema", "suite", "environment", "iterations"):
        if current[field] != previous.get(field):
            return {}, f"Baseline skipped due to a change in {field}"

    def seeds(report):
        return {app["app"]: (app["seed"], app["clock"], app["rows"], app.get("seed_sha256"))
                for app in report["apps"] if "seed" in app}

    if seeds(current) != seeds(previous):
        return {}, "Baseline skipped due to a change in seed data"
    baseline = {(app["app"], s["scenario"]): s["median_ms"]
                for app in previous["apps"] for s in app["scenarios"]}
    return baseline, "Compared with " + (previous.get("commit") or "a local run")


def flag(ms, target, before):
    labels = []
    if ms >= target:
        labels.append("over target")
    if before and ms - before >= max(50, before * 0.20):
        labels.append("regression")
    return ", ".join(labels) or "ok"


def summary(report, previous, title="Doppel comparison timings", proof="All six missing audit writes were detected."):
    baseline, note = compare(report, previous)
    lines = ["## " + title, "", note, "",
             f"Median of {report['iterations']} fresh comparisons per case. Snapshot setup and first runs excluded.",
             "", "| App | Scenario | Size | Requests | First ms | Median ms | Target ms | Change | Result |",
             "|---|---|---|---:|---:|---:|---:|---:|---|"]
    for app in report["apps"]:
        for s in app["scenarios"]:
            name = s["scenario"]
            before = baseline.get((app["app"], name))
            delta = f"{s['median_ms']/before - 1:+.1%}" if before else "—"
            target = TARGET[app["tier"]]
            result = flag(s["median_ms"], target, before)
            lines.append(f"| {app['app']} | {name} | {s['size']} | {s['requests']} | {s['first']['wall_ms']:.1f} "
                         f"| {s['median_ms']:.1f} | {target} | {delta} | {result} |")
    lines.extend(["", proof + " Timings are advisory.", ""])
    return "\n".join(lines)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, default=ROOT / "bin" / ("doppel.exe" if os.name == "nt" else "doppel"))
    parser.add_argument("--iterations", type=int, default=5)
    parser.add_argument("--output", type=Path, default=ROOT / ".doppel-bench" / "results.json")
    parser.add_argument("--storage", default="default", help="identify the storage used for the temporary store")
    parser.add_argument("--baseline", type=Path)
    args = parser.parse_args()
    if not 1 <= args.iterations <= 100:
        parser.error("iterations must be between 1 and 100")
    previous = json.loads(args.baseline.read_text(encoding="utf-8")) if args.baseline else None
    binary = args.binary.resolve()
    report = metadata(binary, args.storage)
    report["iterations"] = args.iterations
    report["apps"] = benchmark(binary, args.iterations)
    table = summary(report, previous)
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
    print(table)


if __name__ == "__main__":
    main()
