#!/usr/bin/env python3
"""Exercise pinned go installs outside a checkout, using only local files."""

import json
import os
from pathlib import Path
import subprocess
import tempfile
import zipfile


ROOT = Path(__file__).resolve().parents[1]
MODULE = "github.com/LynnfiniteOrg/doppel"
REVISION = "0123456789abcdef0123456789abcdef01234567"
PSEUDO = f"v0.0.0-20250102030405-{REVISION[:12]}"
TAG = "v0.1.0-beta.1"


def make_proxy(proxy: Path) -> Path:
    # Go's file proxy encodes uppercase letters as ! followed by lowercase.
    versions = proxy / "github.com/!lynnfinite!org/doppel/@v"
    versions.mkdir(parents=True)
    (versions / "list").write_text("")
    files = subprocess.check_output(
        ["git", "ls-files", "-z", "--", "go.mod", "go.sum", "cmd/doppel", "internal"],
        cwd=ROOT,
    ).decode().rstrip("\0").split("\0")
    for version in (PSEUDO, TAG):
        info = json.dumps({"Version": version, "Time": "2025-01-02T03:04:05Z"})
        (versions / f"{version}.info").write_text(info)
        if version == PSEUDO:
            (versions / f"{REVISION}.info").write_text(info)
            (versions.parent / "@latest").write_text(info)
        (versions / f"{version}.mod").write_bytes((ROOT / "go.mod").read_bytes())
        with zipfile.ZipFile(versions / f"{version}.zip", "w") as archive:
            for name in files:
                archive.write(ROOT / name, f"{MODULE}@{version}/{name}")
    return versions


def check(binary: Path, expected: str, env: dict[str, str]) -> None:
    metadata = subprocess.check_output(
        ["go", "version", "-m", binary], cwd=binary.parent, env=env, text=True
    )
    if not any(line.split()[:3] == ["mod", MODULE, expected] for line in metadata.splitlines()):
        raise SystemExit(f"missing {MODULE} {expected} in go version -m")
    output = subprocess.check_output([binary, "version", "--json"], cwd=binary.parent)
    if json.loads(output) != {"version": expected}:
        raise SystemExit(f"expected {expected}, got {output!r}")
    print(f"verified {expected}", flush=True)


def main() -> None:
    env = dict(
        os.environ, GOTOOLCHAIN="local", GOPROXY="off", GOWORK="off",
        GOVCS="*:off", GOSUMDB="off", GONOPROXY="none", GOFLAGS="", GOENV="off",
        GOTELEMETRY="off", CGO_ENABLED="0",
    )
    cache = subprocess.check_output(
        ["go", "env", "GOMODCACHE"], env=env, cwd=ROOT, text=True
    ).strip()
    with tempfile.TemporaryDirectory(prefix="doppel install ") as tmp:
        root = Path(tmp)
        proxy = root / "proxy"
        versions = make_proxy(proxy)
        # Read dependencies from the existing download cache. Never put
        # synthetic versions in the user's module cache or touch their GOBIN.
        deps = Path(cache) / "cache/download"
        env["GOPROXY"] = f"{proxy.as_uri()},{deps.as_uri()}"
        env["GOMODCACHE"] = str(root / "modules")
        exe = "doppel.exe" if os.name == "nt" else "doppel"
        for pin, expected in ((REVISION, PSEUDO), (TAG, TAG)):
            if pin == TAG:
                (versions / "list").write_text(TAG + "\n")
            dest = root / pin
            subprocess.run(
                ["go", "install", "-modcacherw", "-trimpath", f"{MODULE}/cmd/doppel@{pin}"],
                env=dict(env, GOBIN=str(dest)), cwd=root, check=True,
            )
            check(dest / exe, expected, env)
        check(root / REVISION / exe, PSEUDO, env)


if __name__ == "__main__":
    main()
