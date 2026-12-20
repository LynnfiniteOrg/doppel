"""Time a complete same-code check that moves a queue of jobs using Upstash Redis."""

import argparse
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
from pathlib import Path
import shutil
import statistics
import subprocess
import sys
import tempfile
import time
import urllib.request


class Queue(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/claim":
            jobs = [str(n) for n in range(int(sys.argv[2]))]
            commands = [["LPUSH", "ready", *jobs]]
            commands += [["RPOPLPUSH", "ready", "busy"]] * len(jobs)
            commands += [["LLEN", "ready"], ["LRANGE", "busy", 0, -1]]
            request = urllib.request.Request(
                os.environ["DOPPEL_FAKE_UPSTASH_URL"] + "/pipeline",
                data=json.dumps(commands).encode(),
                headers={"Authorization": "Bearer " + os.environ["DOPPEL_FAKE_UPSTASH_REDIS_TOKEN"],
                         "Content-Type": "application/json"},
            )
            with urllib.request.urlopen(request, timeout=120) as response:
                count, *claims, remaining, busy = [item["result"] for item in json.load(response)]
            if count != len(jobs) or remaining or claims != jobs or busy != jobs[::-1]:
                raise RuntimeError("unexpected queue contents or claim order")
        self.send_response(200)
        self.end_headers()
        self.wfile.write(sys.argv[2].encode())


def benchmark():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binaries", type=Path, nargs="+")
    parser.add_argument("--jobs", type=int, default=75000)
    parser.add_argument("--iterations", type=int, default=3)
    args = parser.parse_args()
    if args.iterations < 1 or args.jobs < 1:
        parser.error("iterations and jobs must be positive")

    def command(mode):
        return [sys.executable, "queue_app.py", mode, str(args.jobs)]

    config = {
        "name": "queue",
        "state": {"type": "sqlite", "databases": ["app.db"]},
        "fakes": {"upstash": {"real_hosts": False}},
        "app": {"command": command("serve"), "ready": {"path": "/health"}},
        "scenarios": {"default": {"command": command("claim")}},
    }
    with tempfile.TemporaryDirectory() as temp:
        app = Path(temp) / "app"
        app.mkdir()
        shutil.copyfile(__file__, app / "queue_app.py")
        (app / "doppel.json").write_text(json.dumps(config), encoding="utf-8")
        samples = [[] for _ in args.binaries]
        for i in range(args.iterations + 1):
            for index in range(len(args.binaries))[:: -1 if i % 2 else 1]:
                binary = args.binaries[index]
                store = Path(temp) / f"store-{index}"
                start = time.perf_counter()
                raw = subprocess.check_output(
                    [binary.resolve(), "check", "--code", ".", "--store", store, "--json"], cwd=app,
                )
                elapsed = time.perf_counter() - start
                result = json.loads(raw)
                for side in ("base", "branch"):
                    run = result[side]
                    if (result["changed"] or not run["ok"] or run["blocked_hosts"]
                            or run["calls"] != {"app": 1, "upstash": 1}):
                        raise RuntimeError(f"unexpected {side} result: {run}")
                print(f"{binary} {i or 'cold'} {elapsed:.3f}s", flush=True)
                if i:
                    samples[index].append(elapsed)
        for binary, times in zip(args.binaries, samples):
            print(f"{binary} warm median {statistics.median(times):.3f}s")


if __name__ == "__main__":
    if sys.argv[1:2] == ["serve"]:
        HTTPServer(("127.0.0.1", int(os.environ["DOPPEL_PORT"])), Queue).serve_forever()
    elif sys.argv[1:2] == ["claim"]:
        with urllib.request.urlopen(os.environ["DOPPEL_APP_URL"] + "/claim", timeout=120) as response:
            if response.read() != sys.argv[2].encode():
                raise RuntimeError("unexpected claim result")
    else:
        benchmark()
