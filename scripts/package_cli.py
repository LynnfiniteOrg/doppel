#!/usr/bin/env python3
"""Build and verify CLI archives. This script has no publication path."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parents[1]
MODULE = "github.com/LynnfiniteOrg/doppel"
BETA = "v0.1.0-beta.1"
TARGETS = ("darwin/arm64", "darwin/amd64", "linux/amd64", "linux/arm64", "windows/amd64")


def documents(version: str) -> list[Path]:
    files = [ROOT / "README.md", ROOT / "docs/install.md"]
    for name in ("LICENSE", "THIRD_PARTY_NOTICES"):
        path = ROOT / name
        if path.is_file() and not path.is_symlink() and path.read_bytes().strip():
            files.append(path)
        elif version == BETA:
            raise SystemExit(f"release requires a reviewed, nonempty {name}")
        else:
            print(f"Development build only, missing {name}. Do not distribute.", flush=True)
    return files


def package(out: Path, version: str, target: str, native: str, docs: list[Path]) -> Path:
    system, arch = target.split("/")
    name = f"doppel_{version}_{system}_{arch}"
    windows = system == "windows"
    archive = out / (name + (".zip" if windows else ".tar.gz"))
    with tempfile.TemporaryDirectory() as work:
        binary = Path(work) / ("doppel.exe" if windows else "doppel")
        subprocess.run(
            ["go", "build", "-trimpath", "-buildvcs=false", "-ldflags",
             f"-s -w -X {MODULE}/internal/cli.Version={version}", "-o", binary, "./cmd/doppel"],
            cwd=ROOT, env=dict(os.environ, CGO_ENABLED="0", GOOS=system, GOARCH=arch), check=True,
        )
        files = {f"{name}/{path.name}": path for path in [binary, *docs]}
        if windows:
            with zipfile.ZipFile(archive, "x", zipfile.ZIP_DEFLATED) as z:
                for member, path in files.items():
                    z.write(path, member)
            with zipfile.ZipFile(archive) as z:
                contents = {member: z.read(member) for member in z.namelist()}
        else:
            with tarfile.open(archive, "x:gz") as tar:
                for member, path in files.items():
                    info = tar.gettarinfo(str(path), arcname=member)
                    info.mode = 0o755 if path == binary else 0o644
                    info.uid = info.gid = 0
                    info.uname = info.gname = ""
                    with path.open("rb") as src:
                        tar.addfile(info, src)
            with tarfile.open(archive) as tar:
                contents = {entry.name: tar.extractfile(entry).read() for entry in tar}
        if contents != {member: path.read_bytes() for member, path in files.items()}:
            raise SystemExit(f"archive contents mismatch for {name}")

        # Inspect the archived bytes, including targets we cannot execute here.
        data = contents[f"{name}/{binary.name}"]
        binary.write_bytes(data)
        metadata = subprocess.check_output(["go", "version", "-m", binary], text=True)
        if (
            version.encode() not in data
            or f"GOOS={system}\n" not in metadata
            or f"GOARCH={arch}\n" not in metadata
        ):
            raise SystemExit(f"unexpected build metadata for {name}")
        if target == native:
            result = subprocess.check_output([binary, "version", "--json"], cwd=work)
            if json.loads(result) != {"version": version}:
                raise SystemExit(f"unexpected CLI version for {name}")
            print(f"Verified native {name}", flush=True)
    return archive


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("version")
    parser.add_argument("--out", type=Path, default=Path("dist"))
    args = parser.parse_args()
    if args.version != BETA and not re.fullmatch("dev-[0-9a-f]{12}", args.version):
        parser.error(f"expected {BETA} or dev- followed by 12 lowercase hex digits")
    docs = documents(args.version)
    host = subprocess.check_output(["go", "env", "GOHOSTOS", "GOHOSTARCH"], text=True)
    native = "/".join(host.split())
    if native not in TARGETS:
        raise SystemExit(f"cannot test a native binary on {native}")
    args.out.mkdir()
    sums = []
    for target in TARGETS:
        archive = package(args.out, args.version, target, native, docs)
        digest = hashlib.sha256(archive.read_bytes()).hexdigest()
        sums.append(f"{digest}  {archive.name}\n")
    (args.out / "SHA256SUMS").write_bytes("".join(sums).encode("ascii"))


if __name__ == "__main__":
    main()
