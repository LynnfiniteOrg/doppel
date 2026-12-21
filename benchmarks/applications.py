"""Checks against the Booking service and a pinned Ghost release with local fakes."""

import argparse
import hashlib
import json
import os
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

import bench

ROOT = Path(__file__).resolve().parents[1]
BOOKING = ROOT / "examples/booking"
GHOST = ROOT / "examples/public/ghost"
REFERENCE = "09ccc23b02e5b35d53957f9aa4a32c1cac8f5209"
BOOKING_ROWS = {"rooms": 12, "users": 2000, "slots": 9000, "bookings": 5000, "sms_messages": 0}
BOOKING_CASES = {
    "availability": "small", "duplicate-signup": "small",
    "default": "medium", "double-booking": "medium",
    "rebook": "large", "group-change": "large",
}
GHOST_CASES = {
    "signup": "small", "webhook": "small",
    "upload": "medium", "browse": "medium",
    "newsletter": "large", "checkout": "large",
}


def booking_config(profile):
    config_name = "doppel.postgres.json" if profile == "booking-pg" else "doppel.json"
    config = json.loads((BOOKING / config_name).read_text(encoding="utf-8"))
    if profile == "booking-128x":
        config["snapshot"]["setup"][0].append("--benchmark-128x")
    # Keep both binaries on the same schedule. The reference CLI predates start_early.
    for scenario in config["scenarios"].values():
        scenario.pop("start_early", None)
    for name in BOOKING_CASES:
        config["scenarios"].setdefault(name, {
            "command": ["node", "booking.mjs", name], "env": {"APP_URL": "${DOPPEL_APP_URL}"}
        })
    return config


def prepare_booking(root, profile):
    path = root / "booking"
    shutil.copytree(BOOKING / "src", path / "src")
    for file in ("package.json", "package-lock.json", "build-providers.mjs", "make-refund-demo.mjs",
                 "scenario.ts", "scenario-double-booking.ts", "doppel.postgres.json"):
        shutil.copy2(BOOKING / file, path / file)
    for directory in ("node_modules", ".providers"):
        source = BOOKING / directory
        if not source.is_dir():
            raise RuntimeError("Run npm ci in examples/booking before benchmarking")
        if os.name == "nt":
            shutil.copytree(source, path / directory)
        else:
            (path / directory).symlink_to(source, target_is_directory=True)
    shutil.copy2(ROOT / "benchmarks/booking.mjs", path)
    config = booking_config(profile)
    (path / "doppel.json").write_text(json.dumps(config), encoding="utf-8")
    subprocess.run(["node", "make-refund-demo.mjs"], cwd=path, stdout=subprocess.DEVNULL, check=True)
    altered = path / ".doppel-no-refund"
    shutil.copy2(path / "booking.mjs", altered)
    return path, altered


def check_seed(profile, snapshot):
    counts = snapshot["rows"]
    if profile == "ghost":
        if len(counts) != 108 or counts["posts"] != 302 or counts["members"] != 400:
            raise ValueError("Incomplete Ghost publication")
    else:
        scale = 128 if profile == "booking-128x" else 1
        expected = {name: n * scale for name, n in BOOKING_ROWS.items()}
        if counts != expected:
            raise ValueError(f"{profile} row counts {counts}, expected {expected}")


# Expected requests per side, including callbacks to the app. A scenario can be
# expensive even with few requests (e.g. newsletter fan-out to 400 members).
BOOKING_CALLS = {
    "availability": {"app": 2},
    "duplicate-signup": {"app": 2, "mail": 1},
    "default": {"app": 6, "mail": 3, "s3": 1, "sms": 6, "stripe": 5},
    "double-booking": {"app": 8, "mail": 3, "s3": 1, "sms": 3, "stripe": 3},
    "rebook": {"app": 12, "mail": 5, "s3": 2, "sms": 9, "stripe": 8},
    "group-change": {"app": 29, "mail": 10, "s3": 6, "sms": 27, "stripe": 24},
}


def booking_ok(name, output, run, tables, missing_refund):
    calls = BOOKING_CALLS[name]
    if missing_refund:
        calls = dict(calls, mail=2, stripe=3)
    if run["calls"] != calls or tables.get("bookings", 0) != calls.get("s3", 0):
        return False
    if name == "availability":
        return not tables and output.get("verified") == name
    if name == "duplicate-signup":
        return tables == {"users": 1} and output.get("verified") == name
    stripe = next(f for f in run["coverage"]["fakes"] if f["name"] == "stripe")
    refunds = {"default": 1, "double-booking": 0, "rebook": 1, "group-change": 3}[name]
    if missing_refund:
        refunds = 0
    if (stripe["webhooks"] != calls["s3"] + refunds
            or ("POST /v1/refunds" in stripe["operations"]) != bool(refunds)):
        return False
    if name == "default":
        return output.get("final_status") == "cancelled"
    if name == "double-booking":
        return output.get("refused") == "slot already booked"
    return output.get("verified") == name


def ghost_ok(name, output, calls, tables):
    if name == "browse":
        return output == {"posts": 286, "pages": 16, "statuses": [200] * 16}
    if name == "upload":
        return output.get("resized") == {"width": 320, "height": 180} and "posts" in tables
    if name == "webhook":
        return calls.get("webhooks") == 1 and any(
            h["event"] == "post.published" and h["status"] == "200" for h in output["hooks"])
    if name == "newsletter":
        return (output.get("email") == "submitted" and output.get("recipients") == 400
                and calls.get("mailgun") == 1 and tables.get("email_recipients") == 400)
    if name == "signup":
        return output.get("status") == "free" and tables.get("members") == 1 and calls.get("mail") == 3
    return (name == "checkout" and output.get("status") == "paid" and output.get("tiers") == ["Supporter"]
            and "members_payment_events" in tables and calls.get("stripe") == 19)


def booking_diff_ok(diff, changed):
    if diff["stale"] or diff["equal"] != (not changed):
        return False
    # Provider-specific sections can add lists beyond the built-in diff sections.
    if any(items for key, items in diff.items()
           if key not in ("calls", "emails") and isinstance(items, list)):
        return False
    calls, emails = diff["calls"], diff["emails"]
    if not changed:
        return not calls and not emails
    if len(calls) != 2 or len(emails) != 1:
        return False
    if any(item["change"] != "only_in_a" or item.get("b") is not None for item in calls + emails):
        return False
    stripe = {c["a"]["kind"]: c["a"] for c in calls}
    if set(stripe) != {"request", "webhook"} or any(
            c["service"] != "stripe" or c["method"] != "POST" or c["status"] != 200 for c in stripe.values()):
        return False
    return (stripe["request"]["path"] == "/v1/refunds"
            and stripe["webhook"]["path"] == "/webhooks/stripe"
            and stripe["webhook"]["request"].get("type") == "charge.refunded"
            and emails[0]["a"]["subject"] == "Refund issued")


def ghost_change(diff):
    return len(diff["responses"] or []) == 11 and all(
        any("@context" in field.get("text", "") for field in response["fields"])
        for response in diff["responses"])


def validate(data, ghost, name, changed=False, *, cold=False):
    if (data["changed"] is not changed or data["snapshot_built"] is not cold or data["stale"]
            or (ghost and changed and not ghost_change(data["diff"]))
            or (not ghost and not booking_diff_ok(data["diff"], changed))):
        raise ValueError(f"{name}: unexpected diff or snapshot state")
    for side in ("base", "branch"):
        run = data[side]
        cov = run["coverage"]
        if (not run["ok"] or run["scenario"] != name or run["exit_code"] or run["blocked_hosts"]
                or cov.get("incomplete") or not cov["tables_observed"]
                or sum(e["count"] for e in cov["endpoints"]) != run["calls"]["app"]):
            raise ValueError(f"{name}: incomplete {side} run")
        output = json.loads(run["output"])
        tables = {t["name"]: t["inserts"] for t in cov["tables"] or []}
        ok = (ghost_ok(name, output, run["calls"], tables) if ghost else
              booking_ok(name, output, run, tables, changed and side == "branch"))
        if not ok:
            raise ValueError(f"{name}: unexpected {side} result or side effects")


def measure(binary, path, store, ghost, name, candidate):
    changed = path != candidate
    elapsed, data = bench.cli(binary, path, store, ["check", "--code", candidate,
                              "--scenario", name, "--control=off"], int(changed), timeout=600)
    validate(data, ghost, name, changed)
    return {"wall_ms": elapsed, **data["cost"]["timings"], "calls": data["base"]["calls"],
            "base_ms": data["base"]["cost"]["timings"], "branch_ms": data["branch"]["cost"]["timings"]}


PROFILES = {"booking": "medium", "booking-pg": "medium", "booking-128x": "large", "ghost": "large"}


def benchmark(binary, profile, ghost_dir, iterations):
    ghost = profile == "ghost"
    with tempfile.TemporaryDirectory(prefix="doppel-app-") as tmp:
        root = Path(tmp)
        store = root / "store"
        if ghost:
            path, altered = ghost_dir, root / "changed"
            subprocess.run(["node", ROOT / "scripts/plant-ghost-change.mjs", path, altered],
                           stdout=subprocess.DEVNULL, check=True)
        else:
            path, altered = prepare_booking(root, profile)
        print(f"Preparing {profile}", file=sys.stderr, flush=True)
        setup, snapshot = bench.cli(binary, path, store, ["snapshot", "base"], timeout=900)
        check_seed(profile, snapshot)
        tier = PROFILES[profile]
        result = {"app": profile, "tier": tier, "target_ms": bench.TARGET[tier],
                  "database": snapshot["state"]["type"], "clock": snapshot["clock"], "seed": snapshot["seed"],
                  "rows": snapshot["rows"], "seed_count": sum(snapshot["rows"].values()),
                  "snapshot_ms": setup, "snapshot_bytes": snapshot["disk_bytes"], "scenarios": []}
        if profile in ("booking", "booking-128x"):
            with (store / "snapshots/base/state/booking.db").open("rb") as db:
                result["seed_sha256"] = hashlib.file_digest(db, "sha256").hexdigest()
        if not iterations:
            return result

        def run(name):
            return measure(binary, path, store, ghost, name, path)

        cases = GHOST_CASES if ghost else BOOKING_CASES
        for name, size in cases.items():
            first = run(name)
            result["scenarios"].append({"scenario": name, "size": size, "requests": first["calls"]["app"],
                                        "first": first, "samples": []})
        bench.sample(result["scenarios"], iterations, run)
        measure(binary, path, store, ghost, "browse" if ghost else "default", altered)
        result["regression_detected"] = "missing structured data" if ghost else "missing refund"
        print(f"Verified {profile} including planted change", file=sys.stderr, flush=True)
        return result


def version(*args):
    return subprocess.check_output(args, text=True).strip()


def metadata(binary, storage, profiles, ghost_dir):
    report = bench.metadata(binary, storage)
    report["reference_commit"] = REFERENCE
    env = report["environment"]
    env["node"] = version("node", "--version")
    env["node_sqlite"] = version("node", "-p", "process.versions.sqlite")
    env["go"] = version("go", "version", "-m", binary).splitlines()[0].split()[-1]
    if "booking-pg" in profiles:
        pg = Path(os.environ["DOPPEL_PG_BIN"]) / "postgres" if os.getenv("DOPPEL_PG_BIN") else "postgres"
        env["postgres"] = version(pg, "--version")
    inputs = [Path(__file__).resolve(), ROOT / "benchmarks/bench.py"]
    if "ghost" in profiles:
        env["ghost"] = (ghost_dir / ".doppel-ghost-ready").read_text().strip()
        if env["ghost"] != "6.77.0" or json.loads((ghost_dir / "package.json").read_text())["version"] != env["ghost"]:
            raise ValueError("Prepare the pinned Ghost release with get-ghost.mjs")
        inputs.extend([GHOST / "get-ghost.mjs", ROOT / "scripts/plant-ghost-change.mjs"])
        for path in GHOST.glob("doppel*"):
            if path.read_bytes() != (ghost_dir / path.name).read_bytes():
                raise ValueError("Refresh the Ghost example with get-ghost.mjs")
            inputs.append(path)
    if any(p != "ghost" for p in profiles):
        inputs.append(ROOT / "benchmarks/booking.mjs")
        inputs.extend((BOOKING / "src").glob("*.ts"))
        inputs.extend((BOOKING / "src").glob("*.cjs"))
        for pattern in ("*.json", "*.mjs", "*.ts"):
            inputs.extend(BOOKING.glob(pattern))
    digest = hashlib.sha256(json.dumps(sorted(profiles)).encode())
    for path in sorted(inputs):
        digest.update(path.relative_to(ROOT).as_posix().encode())
        digest.update(path.read_bytes().replace(b"\r\n", b"\n"))
    report["suite"] = digest.hexdigest()
    return report


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, default=ROOT / "bin" / ("doppel.exe" if os.name == "nt" else "doppel"))
    parser.add_argument("--profile", action="append", choices=PROFILES, help="repeat to select profiles, default all")
    parser.add_argument("--ghost", type=Path, default=ROOT / ".doppel-bench/apps/ghost")
    parser.add_argument("--iterations", type=int, default=5)
    parser.add_argument("--seed-only", action="store_true")
    parser.add_argument("--storage", required=True, help="label for the temporary filesystem, e.g. ssd or ram")
    parser.add_argument("--baseline", type=Path)
    parser.add_argument("--output", type=Path, default=ROOT / ".doppel-bench/applications.json")
    parser.add_argument("--revision", help="Git revision of an externally built binary (default HEAD)")
    args = parser.parse_args()
    if not 1 <= args.iterations <= 100:
        parser.error("iterations must be between 1 and 100")
    binary = args.binary.resolve()
    profiles = list(dict.fromkeys(args.profile or PROFILES))
    ghost_dir = args.ghost.resolve()
    report = metadata(binary, args.storage, profiles, ghost_dir)
    if args.revision:
        report["commit"] = version("git", "-C", ROOT, "rev-parse", "--verify", "--end-of-options",
                                   args.revision + "^{commit}")
    report["iterations"] = 0 if args.seed_only else args.iterations
    previous = json.loads(args.baseline.read_text(encoding="utf-8")) if args.baseline else None
    report["apps"] = [benchmark(binary, p, ghost_dir, report["iterations"]) for p in profiles]
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
    if not args.seed_only:
        print(bench.summary(report, previous, "Application comparisons",
                            "All selected profiles detected their planted changes."))
    for app in report["apps"]:
        print(f"- {app['app']} ({app['database']}) — {app['seed_count']:,} rows across "
              f"{len(app['rows'])} tables, snapshot {app['snapshot_ms']:.0f} ms")


if __name__ == "__main__":
    main()
