"""Time complete same-code newsletter checks. Run with paths to one or more CLI builds."""

import argparse
import http.server
import json
import os
from pathlib import Path
import shutil
import smtplib
import statistics
import subprocess
import sys
import tempfile
import time
import urllib.request


class Newsletter(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/send":
            host = os.environ["DOPPEL_FAKE_SMTP_HOST"]
            port = int(os.environ["DOPPEL_FAKE_SMTP_PORT"])
            with smtplib.SMTP(host, port) as smtp:
                for i in range(int(sys.argv[2])):
                    to = f"member{i}@example.com"
                    smtp.sendmail(
                        "news@example.com", to,
                        f"From: news@example.com\nTo: {to}\n"
                        f"Message-ID: <newsletter-{i}@example.com>\n"
                        "Subject: March newsletter\n\nWelcome!",
                    )
        self.send_response(200)
        self.end_headers()
        self.wfile.write(sys.argv[2].encode())


def benchmark():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binaries", type=Path, nargs="+")
    parser.add_argument("--iterations", type=int, default=5)
    parser.add_argument("--messages", type=int, default=2500)
    args = parser.parse_args()
    if args.iterations < 1 or args.messages < 1:
        parser.error("iterations and messages must be positive")

    def command(mode):
        return [sys.executable, "newsletter.py", mode, str(args.messages)]

    config = {
        "name": "newsletter",
        "state": {"type": "sqlite", "databases": ["app.db"]},
        "fakes": {"mail": {"provider": "smtp"}},
        "app": {
            "command": command("serve"),
            "env": {"PORT": "${DOPPEL_PORT}"},
            "ready": {"path": "/health"},
        },
        "scenarios": {"default": {
            "command": command("send"),
            "env": {"APP_URL": "${DOPPEL_APP_URL}"},
        }},
    }
    with tempfile.TemporaryDirectory() as temp:
        app = Path(temp) / "app"
        app.mkdir()
        shutil.copyfile(__file__, app / "newsletter.py")
        (app / "doppel.json").write_text(json.dumps(config), encoding="utf-8")
        samples = [[] for _ in args.binaries]
        for i in range(args.iterations + 1):
            for index in range(len(args.binaries))[:: -1 if i % 2 else 1]:
                binary = args.binaries[index]
                store = Path(temp) / f"store-{index}"
                start = time.perf_counter()
                raw = subprocess.check_output(
                    [binary.resolve(), "check", "--code", ".", "--store", store, "--json"],
                    cwd=app,
                )
                elapsed = time.perf_counter() - start
                result = json.loads(raw)
                for side in ("base", "branch"):
                    run = result[side]
                    if result["changed"] or not run["ok"] or run["blocked_hosts"] or run["calls"].get("mail") != args.messages:
                        raise RuntimeError(f"unexpected {side} result: {run}")
                print(f"{binary} {'warmup' if not i else i} {elapsed:.3f}s", flush=True)
                if i:
                    samples[index].append(elapsed)
        for binary, times in zip(args.binaries, samples):
            print(f"{binary} median {statistics.median(times):.3f}s")


if __name__ == "__main__":
    if sys.argv[1:2] == ["serve"]:
        http.server.HTTPServer(("127.0.0.1", int(os.environ["PORT"])), Newsletter).serve_forever()
    elif sys.argv[1:2] == ["send"]:
        with urllib.request.urlopen(os.environ["APP_URL"] + "/send") as response:
            if response.read() != sys.argv[2].encode():
                raise RuntimeError("unexpected newsletter response")
    else:
        benchmark()
