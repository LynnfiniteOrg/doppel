"""Select the PR jobs from the actual merge diff, including deleted paths."""

import os
import subprocess

LINUX_DIRS = ("cmd/", "internal/", "e2e/", "tools/", "examples/booking/", "examples/python-orders/")
LINUX_FILES = {
    "go.mod", "go.sum", "scripts/bench-booking.mjs", "scripts/report-slow-tests.py",
    ".github/workflows/ci.yml", "scripts/ci_paths.py", "scripts/ci_go_test.py", "scripts/test_ci_go_test.py",
    "scripts/ci_verify_shards.py", "scripts/test_ci_paths.py",
}
MAC_PREFIXES = ("internal/clone/", "internal/shim/preload", "internal/state/postgres/rename",
                "internal/testutil/space/")
MAC_FILES = {"internal/shim/native.c", ".github/workflows/macos.yml"}
INSTALL_FILES = {".github/workflows/install-smoke.yml", "scripts/install-smoke.py"}


def select(paths, *, same_repo_main):
    jobs = set()
    for path in paths:
        if path.startswith(LINUX_DIRS) or path in LINUX_FILES:
            jobs.add("linux")
        if path.startswith(("internal/proc/", "internal/lock/")):
            jobs.update(("windows", "macos"))
        name = path.rsplit("/", 1)[-1]
        if ("_windows" in name or path.startswith("internal/shim/win32/")
                or path == ".github/workflows/windows.yml"):
            jobs.add("windows")
        if "_darwin" in name or path.startswith(MAC_PREFIXES) or path in MAC_FILES:
            jobs.add("macos")
        if same_repo_main and path in INSTALL_FILES:
            jobs.add("install")
    return jobs


if __name__ == "__main__":
    # A two-deep checkout contains the synthetic merge and both parents.
    # Unlike path filters on the workflow, this also handles PRs over 300 files.
    diff = subprocess.check_output([
        "git", "diff", "--no-renames", "--name-only", "-z",
        os.environ["BASE"], os.environ["GITHUB_SHA"], "--",
    ])
    jobs = select(os.fsdecode(diff).split("\0"), same_repo_main=os.environ["SAME_REPO_MAIN"] == "true")
    for job in ("linux", "windows", "macos", "install"):
        print(f"{job}={str(job in jobs).lower()}")
