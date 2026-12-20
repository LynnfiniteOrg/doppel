"""Shared HTTP transport for one isolated synthetic app."""

import json
import os
import sqlite3
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.request import Request, urlopen

import app


class Handler(BaseHTTPRequestHandler):
    def reply(self, result):
        body = json.dumps(result).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path == "/health":
            self.reply("ready")
        else:
            self.send_error(404)

    def do_POST(self):
        action = self.path[1:]
        key, value = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        with db:
            result = app.handle(db, action, key, value)
            if not os.path.exists("omit-audit"):
                db.execute("INSERT INTO audit(action) VALUES(?)", (action,))
        self.reply(result)


def exercise(name):
    steps = app.cases[name]
    for action, key, value, expected in steps:
        request = Request(os.environ["APP_URL"] + "/" + action, json.dumps([key, value]).encode(),
                          headers={"Content-Type": "application/json"})
        with urlopen(request, timeout=15) as response:
            actual = json.load(response)
            if response.status != 200 or actual != expected:
                raise ValueError(f"{action} expected {expected}, got {actual}")
    print(f"verified {name} {len(steps)}")


if __name__ == "__main__":
    mode = sys.argv[1]
    if mode == "exercise":
        exercise(sys.argv[2])
    else:
        db = sqlite3.connect(os.environ["DB"])
        db.execute("PRAGMA foreign_keys=ON")
        if mode == "seed":
            with db:
                db.execute("CREATE TABLE audit(id INTEGER PRIMARY KEY, action TEXT)")
                app.seed(db, int(sys.argv[2]))
            db.close()
        elif mode == "serve":
            HTTPServer(("127.0.0.1", int(os.environ["PORT"])), Handler).serve_forever()
        else:
            raise ValueError(mode)
