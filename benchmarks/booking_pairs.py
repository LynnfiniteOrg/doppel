"""Compare cold, warm and pooled SQLite Booking checks on two builds."""

import argparse
import hashlib
import json
import os
import statistics
import sys
import tempfile
from pathlib import Path

import applications as apps
import bench

MODES = ("cold", "warm", "pooled")


def fork_count(check):
    return 4 if (check.get("still_clock") or {}).get("compared") else 2


def trial(binary, app, store, mode, forks):
    prep = 0
    if mode == "pooled":
        prep, pool = bench.cli(binary, app, store, ["pool", "warm", "--snapshot", "base", "--size", "2"])
        if pool["created"] != 2 or pool["ready"] != 2:
            raise ValueError("Expected two newly prepared forks")
    wall, result = bench.cli(binary, app, store, ["check", "--code", ".", "--scenario", "default",
                                                 "--control=off"], timeout=900)
    apps.validate(result, False, "default", cold=mode == "cold")
    cost = result["cost"]
    if (cost["forks_created"] != fork_count(result) or cost.get("pooled_forks", 0) != (2 if mode == "pooled" else 0)
            or result["kept"] or not result["diff"]["equal"]):
        raise ValueError(f"Unexpected {mode} comparison or fork count")
    observed = {}
    for side in ("base", "branch"):
        arm = result[side]
        fork = arm["fork"]
        if (arm["run"] != 1 or fork in forks or (store / "forks" / fork).exists()
                or arm["stray_requests"] or arm["stale"]):
            raise ValueError(f"Unexpected {mode} fork reuse, retention or traffic")
        forks.add(fork)
        observed[side] = {k: arm[k] for k in ("calls", "coverage", "output")}
    timings = cost["timings"]
    return {"wall_ms": wall, "pool_prep_ms": prep, "with_prep_ms": round(wall + prep, 2),
            "snapshot_ms": timings.get("snapshot_ms", 0), "fork_ms": timings["fork_ms"],
            "run_ms": timings["run_ms"], "diff_ms": timings["diff_ms"]}, observed


def summarize(pairs, *, large=False):
    summary = {}
    for build in ("before", "after"):
        summary[build] = {}
        for metric in pairs[0][build]:
            values = [pair[build][metric] for pair in pairs]
            summary[build][metric] = {"median": statistics.median(values), "min": min(values), "max": max(values)}
    for metric in ("wall_ms", "with_prep_ms", "saved_ms"):
        if metric not in summary["before"]:
            continue
        before = summary["before"][metric]["median"]
        after = summary["after"][metric]["median"]
        summary[metric] = {"speedup": before / after, "target_ms": before / 10, "met_10x": after <= before / 10}
    if large:
        wall = summary["after"]["wall_ms"]["median"]
        summary["latency"] = {"target_ms": 7000, "gap_ms": max(0, round(wall - 7000, 2)), "met": wall <= 7000}
    return summary


def snapshot_identity(profile, store):
    snapshot = store / "snapshots/base"
    meta = json.loads((snapshot / "snapshot.json").read_text(encoding="utf-8"))
    apps.check_seed(profile, meta)
    identity = {k: meta[k] for k in ("rows", "clock", "seed")}
    with (snapshot / "state/booking.db").open("rb") as db:
        identity["sha256"] = hashlib.file_digest(db, "sha256").hexdigest()
    return identity


def compare(profile, binaries, iterations):
    reference = seed = None
    pairs = []
    with tempfile.TemporaryDirectory(prefix="booking-pairs-") as tmp:
        root = Path(tmp)
        app, changed = apps.prepare_booking(root, profile)
        for i in range(iterations + 1):
            order = ["before", "after"] if i % 2 == 0 else ["after", "before"]
            pair = {"order": order, **{mode: {} for mode in MODES}}
            for build in order:
                binary = binaries[build]
                with tempfile.TemporaryDirectory(dir=root) as fresh:
                    store = Path(fresh)
                    forks = set()
                    for mode in MODES:
                        sample, observed = trial(binary, app, store, mode, forks)
                        if reference is None:
                            reference = observed
                        if observed != reference:
                            raise ValueError("Output, calls or coverage changed between checks")
                        pair[mode][build] = sample
                        print(profile, i or "warmup", build, mode, sample["wall_ms"], file=sys.stderr, flush=True)
                    # Hash after the timed checks so verification cannot warm the database for them.
                    identity = snapshot_identity(profile, store)
                    if seed is None:
                        seed = identity
                    if identity != seed:
                        raise ValueError("Snapshot changed between checks")
                    if not i:
                        apps.measure(binary, app, store, False, "default", changed)
            pairs.append(pair)
    return {"profile": profile, "snapshot": seed, "warmup": pairs[0], "pairs": pairs[1:],
            "summary": {mode: summarize([pair[mode] for pair in pairs[1:]], large=profile == "booking-128x")
                        for mode in MODES}}


def refund_trial(binary, app, code, store, forks):
    changed = code != app
    wall, check = bench.cli(binary, app, store, ["check", "--code", code, "--scenario", "default",
                                               "--control=off", "--keep"], int(changed), timeout=900)
    apps.validate(check, False, "default", changed)
    if not check["kept"] or check["cost"]["forks_created"] != fork_count(check) or check["cost"].get("pooled_forks"):
        raise ValueError("Expected fresh, retained forks")
    names = []
    for side in ("base", "branch"):
        arm = check[side]
        if arm["fork"] in forks or arm["run"] != 1 or arm["stray_requests"] or arm["stale"]:
            raise ValueError(f"Unexpected {side} fork reuse or traffic")
        forks.add(arm["fork"])
        names.append(arm["fork"])
    saved_ms, saved = bench.cli(binary, app, store, ["diff", *names], int(changed), timeout=900)
    if [saved["a"], saved["b"]] != names or not apps.booking_diff_ok(saved, changed):
        raise ValueError("Unexpected saved Booking comparison")
    # Bound disk use to one check's forks in this disposable store.
    bench.cli(binary, app, store, ["rm", *check.get("forks", names)])
    return {"wall_ms": wall, "saved_ms": saved_ms}


def compare_refunds(profile, binaries, iterations):
    pairs, cold = [], {}
    forks = {build: set() for build in binaries}
    with tempfile.TemporaryDirectory(prefix="booking-refunds-") as tmp:
        root = Path(tmp)
        app, altered = apps.prepare_booking(root, profile)
        cases = {"clean": app, "missing_refund": altered}
        seeds = {}
        for build, binary in binaries.items():
            cold[build], _ = trial(binary, app, root / build, "cold", forks[build])
            seeds[build] = snapshot_identity(profile, root / build)
            print(profile, build, "cold", cold[build]["wall_ms"], file=sys.stderr, flush=True)
        if seeds["before"] != seeds["after"]:
            raise ValueError("Booking snapshots differ between builds")
        for i in range(iterations + 1):
            order = ["before", "after"] if i % 2 == 0 else ["after", "before"]
            pair = {"order": order, **{case: {} for case in cases}}
            for case, code in cases.items():
                for build in order:
                    sample = refund_trial(binaries[build], app, code, root / build, forks[build])
                    pair[case][build] = sample
                    print(profile, i or "warmup", build, case, sample, file=sys.stderr, flush=True)
            pairs.append(pair)
    return {"profile": profile, "snapshot": seeds["before"], "cold": cold, "warmup": pairs[0],
            "pairs": pairs[1:], "summary": {
                case: summarize([p[case] for p in pairs[1:]], large=profile == "booking-128x") for case in cases}}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("before", type=Path, help=f"Release CLI built from {apps.REFERENCE}")
    parser.add_argument("after", type=Path)
    parser.add_argument("--profile", choices=["booking", "booking-128x"], required=True)
    parser.add_argument("--iterations", type=int, default=5)
    parser.add_argument("--refunds", action="store_true", help="Verify fresh and saved clean and missing-refund comparisons")
    parser.add_argument("--storage", required=True, help="Label for the filesystem used by TMPDIR")
    parser.add_argument("--candidate", required=True, help="Git revision of the candidate binary")
    args = parser.parse_args()
    if not 1 <= args.iterations <= 100:
        parser.error("iterations must be between 1 and 100")
    if os.getenv("DOPPEL_EPHEMERAL_DIR"):
        parser.error("Unset DOPPEL_EPHEMERAL_DIR so both builds use the same storage")
    temp = os.getenv("TMPDIR")
    if temp and Path(temp).resolve() != Path(tempfile.gettempdir()).resolve():
        parser.error("TMPDIR must be a writable temporary directory")
    binaries = {"before": args.before.resolve(strict=True), "after": args.after.resolve(strict=True)}
    report = apps.metadata(binaries["after"], args.storage, [args.profile], None)
    report["harness_commit"] = report["commit"]
    report["reference_go"] = apps.version("go", "version", "-m", binaries["before"]).splitlines()[0].split()[-1]
    report["commit"] = apps.version("git", "-C", apps.ROOT, "rev-parse", "--verify", "--end-of-options",
                                    args.candidate + "^{commit}")
    report["reference_binary_sha256"] = hashlib.sha256(binaries["before"].read_bytes()).hexdigest()
    report["iterations"] = args.iterations
    runner = compare_refunds if args.refunds else compare
    report.update(runner(args.profile, binaries, args.iterations))
    print(json.dumps(report, indent=2))


if __name__ == "__main__":
    main()
