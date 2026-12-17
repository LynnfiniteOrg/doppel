#!/usr/bin/env python3
"""Run from the workflow workspace containing source/ and optionally package/."""

import hashlib
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import zipfile

MODULE = "github.com/LynnfiniteOrg/doppel"
EXE = "doppel.exe" if os.name == "nt" else "doppel"


def smoke(binary: Path, version: str, project: Path) -> None:
    binary = binary.absolute()
    project.mkdir()
    (project / "package.json").write_text('{"name":"demo","scripts":{"start":"node server.js"}}')
    (project / "server.js").write_text('console.log("/health");')
    path = str(binary.parent) + os.pathsep + os.environ["PATH"]
    found = shutil.which("doppel", path=path)
    if not found or Path(found) != binary or binary.is_symlink():
        raise SystemExit("PATH resolved a different doppel executable")

    def run(command):
        return json.loads(subprocess.check_output(
            [binary, command, "--json"], cwd=project, env=dict(os.environ, PATH=path)
        ))

    if run("version") != {"version": version}:
        raise SystemExit(f"{project.name}: expected version {version}")
    result = run("init")
    config = json.loads((project / "doppel.json").read_bytes())
    if result["detected"]["runtime"] != "node" or config != result["config"]:
        raise SystemExit("init did not write the expected Node config")
    print(f"{project.name}: verified executable, version {version} and init", flush=True)


def pinned_version(binary: Path, rev: str) -> str:
    info = subprocess.check_output(["go", "version", "-m", binary], text=True)
    fields = [line.split() for line in info.splitlines()]
    versions = [row[2] for row in fields if row[:2] == ["mod", MODULE]]
    if (["path", MODULE + "/cmd/doppel"] not in fields or len(versions) != 1 or
            not re.fullmatch(r"v\d+\.\d+\.\d+-\d{14}-" + rev[:12], versions[0])):
        raise SystemExit("go install produced the wrong command or module revision")
    print(f"Private go install: {MODULE} {versions[0]}", flush=True)
    return versions[0]


def verify(data: bytes, digest: str) -> None:
    if hashlib.sha256(data).hexdigest() != digest:
        raise ValueError("archive SHA-256 mismatch")


def archive(root: Path, version: str) -> None:
    system, arch = subprocess.check_output(["go", "env", "GOHOSTOS", "GOHOSTARCH"], text=True).split()
    name = f"doppel_{version}_{system}_{arch}"
    filename = name + (".zip" if system == "windows" else ".tar.gz")
    package = Path("package")
    sums = (package / "SHA256SUMS").read_text().splitlines()
    matches = [digest for digest, file in (line.split() for line in sums)
               if file in (filename, "./" + filename)]
    if len(matches) != 1:
        raise SystemExit(f"expected one checksum for {filename}")
    path = package / filename
    data = path.read_bytes()
    verify(data, matches[0])
    try:
        verify(data + b"!", matches[0])
    except ValueError:
        print(f"{filename}: verified SHA-256 and rejected tampered copy", flush=True)
    else:
        raise SystemExit("accepted a damaged archive")

    # Read only the expected regular file, never extract arbitrary archive paths.
    dest = root / name
    dest.mkdir()
    binary = dest / EXE
    member = f"{name}/{EXE}"
    if system == "windows":
        with zipfile.ZipFile(io.BytesIO(data)) as z:
            binary.write_bytes(z.read(member))
    else:
        with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as tar:
            entry = tar.getmember(member)
            if not entry.isfile() or not entry.mode & 0o100:
                raise SystemExit("missing executable mode on packaged doppel")
            binary.write_bytes(tar.extractfile(entry).read())
            binary.chmod(0o700)
    smoke(binary, version, root / "package install")


def main() -> None:
    rev, installed = sys.argv[1:]
    binary = Path(installed) / EXE
    module_version = pinned_version(binary, rev)
    # Before the pinned-install guide, the CLI always printed dev and the
    # package workflow produced only Unix archives with seven-digit IDs.
    legacy = not Path("source/docs/install.md").exists()
    with tempfile.TemporaryDirectory(prefix="install smoke ") as tmp:
        root = Path(tmp)
        smoke(binary, "dev" if legacy else module_version, root / "private install")
        smoke(Path("source/bin") / EXE, "dev", root / "checkout build")
        if Path("package").is_dir():
            if legacy and os.name == "nt":
                print("This revision has no Windows archive")
            else:
                archive(root, "dev-" + rev[:7 if legacy else 12])


if __name__ == "__main__":
    main()
