"""Run the Linux PR shards locally and compare their completions with Go discovery."""

import argparse
from collections import defaultdict
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

import ci_go_test as ci


def linux_suites():
    workflow = Path(__file__).resolve().parents[1] / ".github/workflows/ci.yml"
    # Read the simple list in test-linux, rejecting changes we cannot reproduce.
    linux = workflow.read_text().partition("\n  test-linux:\n")[2].partition("\n    runs-on:")[0]
    suites = re.findall(r"^ +- (.+)$", linux, re.MULTILINE)
    expected = [
        *(f"packages-{i + 1}" for i in range(ci.PACKAGE_JOBS)),
        *(f"e2e-{i + 1}" for i in range(len(suites) - ci.PACKAGE_JOBS)),
    ]
    if len(suites) <= ci.PACKAGE_JOBS or suites != expected:
        raise ValueError(f"Unexpected Linux PR matrix: {suites}")
    return suites


def discover(lines):
    # The JSON stream keeps each listed name paired with its Go import path.
    expected = set()
    for line in lines:
        event = json.loads(line)
        name = event.get("Output", "").rstrip("\r\n")
        if event["Action"] == "output" and name.startswith(("Test", "Fuzz", "Example")):
            expected.add((event["Package"], name))
    if not expected:
        raise ValueError("Go discovered no top-level tests")
    return expected


def check_coverage(expected, logs):
    completed = defaultdict(list)
    errors = []
    for suite, path in logs.items():
        parents = set()
        with path.open(encoding="utf-8") as lines:
            for line in lines:
                event = json.loads(line)
                name = event.get("Test")
                if not name:
                    continue
                top, slash, _ = name.partition("/")
                key = event["Package"], top
                if slash:
                    parents.add(key)
                elif event["Action"] in ("pass", "fail", "skip"):
                    completed[key].append(suite)
        for package, name in sorted(parents):
            if suite not in completed.get((package, name), ()):
                errors.append(f"subtest without parent in {suite}: {package} {name}")

    for package, name in sorted(expected | completed.keys()):
        key = package, name
        suites = completed.get(key, [])
        if not suites:
            errors.append(f"missing: {package} {name}")
        if key not in expected:
            errors.append(f"unexpected: {package} {name} in {', '.join(suites)}")
        if len(suites) > 1:
            errors.append(f"duplicate: {package} {name} in {', '.join(suites)}")
    return errors


def main(argv=None):
    argparse.ArgumentParser(description=__doc__).parse_args(argv)
    suites = linux_suites()
    os.environ.update(DOPPEL_REQUIRE_POSTGRES="1", GOPROXY="off")
    expected = discover(ci.go_lines("test", "-json", "-list", "^(Test|Fuzz|Example)", "./..."))
    directory = Path(tempfile.mkdtemp(prefix="doppel-shards-"))
    print(f"Discovered {len(expected)} top-level tests. Logs in {directory}", flush=True)
    logs = {}
    errors = []
    for index, suite in enumerate(suites):
        print(f"[{index + 1}/{len(suites)}] {suite}", flush=True)
        logs[suite] = directory / f"{suite}.jsonl"
        with logs[suite].open("w") as output:
            result = subprocess.run(
                [sys.executable, ci.__file__, str(index), str(len(suites))], stdout=output,
            )
        if result.returncode:
            errors.append(f"{suite} failed (exit {result.returncode}), see {logs[suite]}")
    errors.extend(check_coverage(expected, logs))
    if errors:
        raise SystemExit("\n".join(errors))
    print(f"Verified {len(expected)} top-level tests exactly once across {len(suites)} shards.")


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError) as error:
        raise SystemExit(str(error)) from error
