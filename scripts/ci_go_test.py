"""Split the Go suite across runners using Go's test discovery."""

import argparse
from collections import Counter
import json
import re
import subprocess
import sys


# Package jobs come first. The PR matrix uses three.
PACKAGE_JOBS = 3

# Approximate costs from Linux PRs #18–20 and a local two-CPU run, in units
# of six seconds. Serial tests occupy both CPUs.
# These are scheduling hints only. New and renamed tests get weight one.
E2E_WEIGHTS = {
    "TestAgentWorkflowSummaryCoverageAndExpect": 8,
    "TestBenchHarnessTimesEachBackend": 6,
    "TestCheckSerializesSameCheckout": 6,
    "TestConcurrentForksAreIsolated": 6,
    "TestCheckControl": 5,
    "TestCheckMultiControlAndExpect": 5,
    "TestCheckMultiParallelWallTime": 5,
    "TestCheck": 4,
    "TestCheckAllScenarios": 4,
    "TestCheckControlExpect": 4,
    "TestRebuiltSnapshotPreservesForks": 4,
    "TestRunSetupMigratesTheFork": 4,
    "TestStreamPerRequestContainsAPlantedDraw": 4,
    "TestAppIdleAfterResponse": 3,
    "TestCheckAllCommandAndReplayScenarios": 3,
    "TestCheckMultiErrorKeepsOtherResults": 3,
    "TestCheckMultiSetupCheckoutSafety": 3,
    "TestExpectedChanges": 3,
    "TestFileNoiseWithControl": 3,
    "TestPlantedInvoiceBugs": 3,
    "TestSnapshotRebuildDuringRun": 3,
    "TestStaleSnapshotLoop": 3,
    "TestStateDumpCacheMatchesFullDump": 3,
    "TestCheckControlExpectPartlyNoisyText": 2,
    "TestCheckScenarioFlagsAndBaseSelection": 2,
    "TestClockFixedStallsElapsedTime": 2,
    "TestConcurrentChecksBuildSnapshot": 2,
    "TestDirectRequestWaitsForTheApp": 2,
    "TestRunSetupRetainsMigrationValues": 2,
    "TestS3MultipartUploads": 2,
    "TestWaitSQLPredicateAcrossBackends": 2,
}


# Rough seconds from Linux PR #20 and a local two-CPU run. Allow one unit
# even for short or new packages to distribute build and link work.
PACKAGE_WEIGHTS = {
    "shim": 30,
    "diff": 25,
    "engine": 20,
    "state/postgres": 10,
    "appidle": 3,
    "projectinit": 3,
}


def go_lines(*args):
    result = subprocess.run(["go", *args], stdout=subprocess.PIPE, text=True)
    if result.returncode:
        sys.stderr.write(result.stdout)
        raise SystemExit(result.returncode)
    return result.stdout.splitlines()


def select_shard(items, index, count, weight):
    if not 0 <= index < count:
        raise ValueError(f"Invalid job index {index} for {count} jobs")
    if len(items) < count or "" in items or len(set(items)) != len(items):
        raise ValueError("Expected distinct names and at least one item per job")

    # Start the longest jobs first. Stable sorting and the first minimum
    # let all runners independently compute the same assignments.
    loads = [0] * count
    selected = []
    for item in sorted(items, key=weight, reverse=True):
        job = loads.index(min(loads))
        loads[job] += weight(item)
        if job == index:
            selected.append(item)
    return selected


def select_packages(packages, index, count):
    def weight(path):
        return PACKAGE_WEIGHTS.get(path.partition("/internal/")[2], 1)

    return select_shard(sorted(packages), index, count, weight)


def select_tests(listing, shard, count):
    # Let Go resolve build constraints and keep subtests with their parent.
    names = [line for line in listing if line.startswith(("Test", "Fuzz", "Example"))]
    assigned = set(select_shard(names, shard - 1, count, lambda name: E2E_WEIGHTS.get(name, 1)))
    selected = [name for name in names if name in assigned]
    print(f"e2e shard {shard}/{count}: {len(selected)} of {len(names)} top-level tests", file=sys.stderr)
    return selected


def test_plan(index, job_count, package_jobs=PACKAGE_JOBS):
    if not 0 <= index < job_count or not 1 <= package_jobs < job_count:
        raise ValueError("Expected a valid job index, at least one package job and at least one e2e shard")
    if index < package_jobs:
        e2e, = go_lines("list", "./e2e")
        packages = go_lines("list", "./...")
        packages.remove(e2e)
        return select_packages(packages, index, package_jobs), []
    listing = go_lines("test", "-list", "^(Test|Fuzz|Example)", "./e2e")
    selected = select_tests(listing, index - package_jobs + 1, job_count - package_jobs)
    pattern = "^(" + "|".join(re.escape(name) for name in selected) + ")$"
    return ["-run", pattern, "./e2e"], selected


def report(lines):
    completed = Counter()
    for line in lines:
        sys.stdout.write(line)
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            sys.stderr.write(line)
            continue
        name = event.get("Test", "")
        output = event.get("Output", "")
        if event["Action"] in ("output", "build-output") and (not name or output.startswith("panic:")):
            sys.stderr.write(output)
        if name and "/" not in name and event["Action"] in ("pass", "fail", "skip"):
            completed[name] += 1
    return completed


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("index", type=int, help="zero-based job index")
    parser.add_argument("job_count", type=int, help="total package and e2e jobs")
    parser.add_argument("--package-jobs", type=int, default=PACKAGE_JOBS, metavar="N",
                        help="number of leading jobs for non-e2e packages (default: %(default)s)")
    parser.add_argument("--timeout", default="30m", help="go test timeout (default: %(default)s)")
    options = parser.parse_args(argv)
    args, selected = test_plan(options.index, options.job_count, options.package_jobs)
    if options.index == 0:
        subprocess.run([sys.executable, "-m", "unittest", "discover", "-s", "scripts"], check=True)
    with subprocess.Popen(
        ["go", "test", "-json", "-count=1", f"-timeout={options.timeout}", *args],
        stdout=subprocess.PIPE, text=True, encoding="utf-8",
    ) as process:
        completed = report(process.stdout)
    if process.returncode:
        raise SystemExit(process.returncode)
    if selected and completed != Counter(selected):
        raise SystemExit(f"Unexpected top-level test completions: expected {selected}, got {completed}")


if __name__ == "__main__":
    main()
