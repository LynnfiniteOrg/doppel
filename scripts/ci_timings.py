"""Compare successful Linux-only Doppel PR runs. Print Markdown, using gh for read-only API access."""

from __future__ import annotations

import argparse
from dataclasses import dataclass
from datetime import datetime
import io
import json
import re
from statistics import median
import subprocess
import zipfile


REPO = "LynnfiniteOrg/doppel"
URL = f"https://github.com/{REPO}"


@dataclass
class Shard:
    name: str
    seconds: int
    setup: float
    offline: float
    discovery: float | None = None
    go: float | None = None


@dataclass
class Run:
    number: int
    sha: str
    runner: str
    finish: str
    wait: int
    total: int
    shards: list[Shard]


def elapsed(start, end):
    def parse(value):
        return datetime.fromisoformat(value.replace("Z", "+00:00"))

    seconds = (parse(end) - parse(start)).total_seconds()
    if seconds < 0:
        raise ValueError("timestamps out of order")
    return seconds


def duration(job):
    return int(elapsed(job["started_at"], job["completed_at"]))


def shard_timing(name, job, log):
    # The offline step wraps discovery and execution. Its next step prints
    # the slowest tests. Log timestamps preserve sub-second boundaries.
    def marker(pattern):
        matches = re.findall(r"^(\S+) " + pattern, log, re.MULTILINE)
        if len(matches) != 1:
            raise ValueError(f"{name}: expected one log marker for {pattern}")
        return matches[0]

    start = marker(r"##\[group\]Run set -o pipefail")
    end = marker(r'##\[group\]Run if \[ -f .*?/test-results\.jsonl" \]')
    shard = Shard(name, duration(job), elapsed(job["started_at"], start), elapsed(start, end))
    if name.startswith("e2e-"):
        index = int(name.split("-")[1])
        selected = marker(rf"e2e shard {index}/\d+:")
        shard.discovery = elapsed(start, selected)
        if shard.discovery > shard.offline:
            raise ValueError(f"{name}: discovery finished outside the offline step")
        _, seconds = marker(r"ok\s+\S+/e2e\s+([\d.]+)s\b")
        shard.go = float(seconds)
    return shard


def measure(run, jobs, logs):
    active = {}
    for job in jobs:
        name = job["name"]
        if job["conclusion"] == "skipped" and not name.startswith("test-linux ("):
            continue
        if name in active or job["conclusion"] != "success":
            raise ValueError(f"expected one successful job for {name}")
        active[name] = job
    if "plan" not in active or "pr-check" not in active:
        raise ValueError("missing plan or pr-check")
    shards = []
    labels = set()
    for name, job in active.items():
        if name in ("plan", "pr-check"):
            continue
        match = re.fullmatch(r"test-linux \((packages(?:-\d+)?|e2e-\d+)\)", name)
        if not match:
            raise ValueError(f"unexpected job {name}, choose a Linux-only PR")
        labels.add(", ".join(job["labels"]))
        if name not in logs:
            raise ValueError(f"missing archived log for {name}")
        shards.append(shard_timing(match[1], job, logs[name]))
    groups = {s.name.split("-")[0] for s in shards}
    if groups != {"packages", "e2e"}:
        raise ValueError("expected both package and e2e jobs")
    if len(labels) != 1:
        raise ValueError("mixed Linux runner labels")
    shards.sort(key=lambda s: (s.name.startswith("e2e-"), int(s.name.partition("-")[2] or 0)))
    finish = active["pr-check"]["completed_at"]
    return Run(run["id"], run["head_sha"], labels.pop(), finish,
               int(elapsed(run["created_at"], finish)), sum(map(duration, active.values())), shards)


def fetch(number):
    def api(suffix):
        return subprocess.check_output(["gh", "api", f"repos/{REPO}/actions/runs/{number}{suffix}"])

    run = json.loads(api(""))
    if run["path"] != ".github/workflows/ci.yml" or run["event"] != "pull_request":
        raise ValueError("choose a CI pull request run, excluding nightly and manual runs")
    if run["run_attempt"] != 1 or run["conclusion"] != "success":
        raise ValueError("choose a successful run without retries")
    data = json.loads(api("/jobs?per_page=100"))
    if len(data["jobs"]) != data["total_count"]:
        raise ValueError("incomplete job list")
    with zipfile.ZipFile(io.BytesIO(api("/logs"))) as archive:
        logs = {}
        for path in archive.namelist():
            match = re.fullmatch(r"\d+_(test-linux \([^)]+\))\.txt", path)
            if match:
                logs[match[1]] = archive.read(path).decode("utf-8-sig")
    return measure(run, data["jobs"], logs)


def report(before, after):
    groups = [("Before", before), ("After", after)]
    if len({run.runner for run in before + after}) != 1:
        raise ValueError("choose matching runner types")
    print(f"Linux runner: `{before[0].runner}`. All durations are in seconds.\n")
    print("| Group | Runs | Median wait | Median runner total | Median slowest job |")
    print("| --- | ---: | ---: | ---: | ---: |")
    for label, runs in groups:
        wait = median(r.wait for r in runs)
        total = median(r.total for r in runs)
        slow = median(max(s.seconds for s in r.shards) for r in runs)
        print(f"| {label} | {len(runs)} | {wait:g} | {total:g} | {slow:g} |")

    print("\n| Group | PR run | Head commit | pr-check finished (UTC) | Wait | Linux tests | Runner total | Slowest Linux job |")
    print("| --- | --- | --- | --- | ---: | ---: | ---: | --- |")
    for label, runs in groups:
        for r in runs:
            longest = max(s.seconds for s in r.shards)
            slow = ", ".join(sorted(s.name for s in r.shards if s.seconds == longest))
            print(f"| {label} | [{r.number}]({URL}/actions/runs/{r.number}) | "
                  f"[`{r.sha[:8]}`]({URL}/commit/{r.sha}) | {r.finish} | "
                  f"{r.wait} | {sum(s.seconds for s in r.shards)} | {r.total} | {slow} ({longest}) |")

    for r in before + after:
        print(f"\n### Run {r.number}\n")
        print("| Shard | Job | Setup | Offline | Discovery | Execution | Go e2e |")
        print("| --- | ---: | ---: | ---: | ---: | ---: | ---: |")
        for s in r.shards:
            parts = "— | — | —"
            if s.discovery is not None:
                parts = f"{s.discovery:.1f} | {s.offline - s.discovery:.1f} | {s.go:.1f}"
            print(f"| {s.name} | {s.seconds} | {s.setup:.1f} | {s.offline:.1f} | {parts} |")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--before", type=int, nargs="+", required=True, metavar="RUN_ID")
    parser.add_argument("--after", type=int, nargs="+", required=True, metavar="RUN_ID")
    args = parser.parse_args()
    numbers = args.before + args.after
    if len(set(numbers)) != len(numbers):
        parser.error("use each run only once")
    runs = []
    for number in numbers:
        try:
            runs.append(fetch(number))
        except (KeyError, ValueError, zipfile.BadZipFile, OSError, subprocess.CalledProcessError) as exc:
            parser.error(f"run {number}: {exc}")
    try:
        report(runs[:len(args.before)], runs[len(args.before):])
    except ValueError as exc:
        parser.error(str(exc))


if __name__ == "__main__":
    main()
