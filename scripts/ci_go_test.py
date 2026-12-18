"""Split the offline Linux suite across runners without a maintained test list."""

from collections import Counter
import json
import re
import subprocess
import sys


def go_lines(*args):
    result = subprocess.run(["go", *args], stdout=subprocess.PIPE, text=True)
    if result.returncode:
        sys.stderr.write(result.stdout)
        raise SystemExit(result.returncode)
    return result.stdout.splitlines()


def select_tests(listing, shard, count):
    if not 1 <= shard <= count:
        raise ValueError(f"Invalid e2e shard {shard} of {count}")
    # Let Go resolve build constraints. Keep subtests with their parent and
    # interleave tests from each file so similar workloads land on different hosts.
    names = [line for line in listing if line.startswith(("Test", "Fuzz", "Example"))]
    selected = names[shard - 1::count]
    if not selected or len(set(names)) != len(names):
        raise ValueError("Empty shard or duplicate test names in go test -list")
    print(f"e2e shard {shard}/{count}: {len(selected)} of {len(names)} top-level tests", file=sys.stderr)
    return selected


def test_plan(index, job_count):
    if not 0 <= index < job_count or job_count < 2:
        raise ValueError("Expected a packages job and at least one e2e shard")
    if index == 0:
        e2e, = go_lines("list", "./e2e")
        packages = go_lines("list", "./...")
        packages.remove(e2e)
        if not packages:
            raise ValueError("No Go packages outside ./e2e")
        return packages, []
    listing = go_lines("test", "-list", "^(Test|Fuzz|Example)", "./e2e")
    selected = select_tests(listing, index, job_count - 1)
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


if __name__ == "__main__":
    args, selected = test_plan(int(sys.argv[1]), int(sys.argv[2]))
    if not selected:
        subprocess.run([sys.executable, "-m", "unittest", "discover", "-s", "scripts"], check=True)
    with subprocess.Popen(
        ["go", "test", "-json", "-count=1", "-timeout=30m", *args],
        stdout=subprocess.PIPE, text=True, encoding="utf-8",
    ) as process:
        completed = report(process.stdout)
    if process.returncode:
        raise SystemExit(process.returncode)
    if selected and completed != Counter(selected):
        raise SystemExit(f"Unexpected top-level test completions: expected {selected}, got {completed}")
