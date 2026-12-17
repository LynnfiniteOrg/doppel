#!/usr/bin/env python3
"""Summarize `go test -json` output: print failures, top slow tests, and e2e warnings.

Reads JSON event lines from a file (or stdin), prints any failing test output,
prints the top N slowest tests, and warns or fails if any non-Postgres,
non-public e2e test exceeds a latency budget.
"""

from __future__ import annotations

import argparse
import json
import sys
from collections import defaultdict
from pathlib import Path


def parse_args() -> argparse.Namespace:
    p = argparse.ArgumentParser(description="Summarize go test -json timings and failures")
    p.add_argument("input", nargs="?", help="Path to go test -json output (default: stdin)")
    p.add_argument("--top", type=int, default=10, help="Number of slowest tests to print")
    p.add_argument(
        "--warn-e2e-seconds",
        type=float,
        default=20.0,
        help="Warn on non-Postgres, non-public e2e tests slower than this (default: 20s)",
    )
    p.add_argument(
        "--fail-e2e-seconds",
        type=float,
        default=0.0,
        help="Fail (exit 1) if any non-Postgres, non-public e2e test exceeds this (0 disables)",
    )
    return p.parse_args()


def is_exempt_e2e(test_name: str, postgres_parents: set[str]) -> bool:
    lower = test_name.lower()
    if "postgres" in lower or test_name.startswith("TestPublic") or "container" in lower:
        return True
    if test_name in postgres_parents:
        return True
    return False


def main() -> int:
    args = parse_args()
    stream = Path(args.input).open("r", encoding="utf-8", errors="replace") if args.input else sys.stdin
    durations: list[tuple[float, str, str, str]] = []
    postgres_parents: set[str] = set()
    test_outputs: dict[tuple[str, str], list[str]] = defaultdict(list)
    failed_tests: list[tuple[str, str]] = []
    with stream:
        for line in stream:
            line = line.strip()
            if not line.startswith("{"):
                continue
            try:
                ev = json.loads(line)
            except json.JSONDecodeError:
                continue
            action = ev.get("Action")
            pkg = ev.get("Package", "")
            test = ev.get("Test")
            if action == "output" and test and ev.get("Output"):
                test_outputs[(pkg, test)].append(ev["Output"])
            elapsed = ev.get("Elapsed")
            if action in ("pass", "fail") and test and isinstance(elapsed, (int, float)):
                durations.append((float(elapsed), pkg, test, action))
                if "/" in test and "postgres" in test.lower():
                    postgres_parents.add(test.split("/", 1)[0])
                if action == "fail":
                    failed_tests.append((pkg, test))

    if failed_tests:
        print("Failed tests:")
        for pkg, test in failed_tests:
            short_pkg = pkg.removeprefix("github.com/LynnfiniteOrg/doppel/")
            print(f"  FAIL {short_pkg}::{test}")
            for chunk in test_outputs.get((pkg, test), [])[-30:]:
                sys.stdout.write("    " + chunk)

    durations.sort(reverse=True)
    if not durations:
        print("report-slow-tests: no test timing events found")
        return 0

    print(f"Top {min(args.top, len(durations))} slowest tests:")
    for elapsed, pkg, test, action in durations[: args.top]:
        short_pkg = pkg.removeprefix("github.com/LynnfiniteOrg/doppel/")
        print(f"  {elapsed:7.2f}s  [{action}] {short_pkg}::{test}")

    over_warn: list[tuple[float, str]] = []
    over_fail: list[tuple[float, str]] = []
    for elapsed, pkg, test, _ in durations:
        if not pkg.endswith("/e2e") or is_exempt_e2e(test, postgres_parents):
            continue
        if args.fail_e2e_seconds > 0 and elapsed > args.fail_e2e_seconds:
            over_fail.append((elapsed, test))
        elif args.warn_e2e_seconds > 0 and elapsed > args.warn_e2e_seconds:
            over_warn.append((elapsed, test))

    for elapsed, test in over_warn:
        print(f"::warning::Slow non-Postgres e2e test: {test} took {elapsed:.2f}s (warn > {args.warn_e2e_seconds:.0f}s)")
    if over_fail:
        for elapsed, test in over_fail:
            print(f"::error::e2e test exceeded latency budget: {test} took {elapsed:.2f}s (limit {args.fail_e2e_seconds:.0f}s)")
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
