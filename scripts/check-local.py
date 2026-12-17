#!/usr/bin/env python3
"""Fast local verification across Windows, Linux, and macOS compilation targets.

Run before starting review loops so OS-specific API mismatches fail locally in
seconds instead of surviving multiple review rounds.
"""

from __future__ import annotations

import os
import subprocess
import sys
import tempfile


TARGETS: list[tuple[str, dict[str, str]]] = [
    ("linux/amd64", {"GOOS": "linux", "GOARCH": "amd64", "CGO_ENABLED": "0"}),
    ("darwin/arm64", {"GOOS": "darwin", "GOARCH": "arm64", "CGO_ENABLED": "0"}),
    ("windows/amd64", {"GOOS": "windows", "GOARCH": "amd64", "CGO_ENABLED": "0"}),
]


def run(label: str, cmd: list[str], extra_env: dict[str, str] | None = None) -> int:
    print(f"==> {label}: {' '.join(cmd)}", flush=True)
    env = os.environ.copy()
    if extra_env:
        env.update(extra_env)
    res = subprocess.run(cmd, env=env)
    if res.returncode != 0:
        print(f"FAILED: {label} (exit {res.returncode})", file=sys.stderr)
    return res.returncode


def main() -> int:
    if (rc := run("doppellint", ["go", "run", "./tools/doppellint"])) != 0:
        return rc
    for name, extra_env in TARGETS:
        if (rc := run(f"go vet ({name})", ["go", "vet", "./..."], extra_env)) != 0:
            return rc
        with tempfile.TemporaryDirectory(prefix="doppel-xcompile-") as out_dir:
            if (rc := run(f"compile tests ({name})", ["go", "test", "-c", "-o", out_dir + os.sep, "./..."], extra_env)) != 0:
                return rc
    print("All local cross-OS checks passed.")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
