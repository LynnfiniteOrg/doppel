"""Run inside the disposable example image, with /base as the working directory."""

import base64
import json
import os
from pathlib import Path
import shutil
import subprocess
from urllib.parse import urlencode

app = os.environ["APP"]
subprocess.run(["doppel", "init"], check=True)
config = Path("doppel.json")
draft = json.loads(config.read_text())

request = {"method": "GET", "path": "/", "status": 200}
if app == "rails":
    draft["env"].update(
        RAILS_ENV="test",
        SECRET_KEY_BASE="doppel-test-only",  # Prevent Rails from creating tmp/local_secret.txt.
        BOOTSNAP_READONLY="1",
        RUBYOPT="-rbundler/setup -rbootsnap/setup -rzeitwerk -rdoppel_shim",
        SCHEMA="${DOPPEL_STATE_DIR}/schema.rb",
    )
    # RUBYOPT already loads Bundler. Keep the migration and its schema dump on each fork.
    draft["run"] = {"setup": [["ruby", "bin/rails", "db:migrate"]], "setup_isolated": True}
    draft["app"]["command"] = ["ruby", "-S", "puma", "-C", "-", "-b", "unix://${DOPPEL_APP_SOCKET}"]
    draft["app"]["ready"]["path"] = "/up"
    draft["snapshot"]["setup"].append([
        "bundle", "exec", "rails", "runner", 'Product.create!(name: "Doppel", inventory_count: 0)'
    ])
    form = urlencode({"subscriber[email]": "reader@example.org"})
    request = {
        "method": "POST", "path": "/products/1/subscribers", "status": 302,
        "headers": {"Content-Type": ["application/x-www-form-urlencoded"]},
        "body": base64.b64encode(form.encode()).decode(),
    }
elif app == "django":
    # The home page counts visits. Use the book list for readiness and skip the seed probe.
    draft["run"]["setup"][0].insert(1, "-B")  # Read existing bytecode without writing into shared directories.
    draft["run"]["setup_isolated"] = True
    draft["app"]["ready"]["path"] = "/catalog/books/"
    del draft["snapshot"]["seed"]
    request["path"] = "/catalog/"
elif app == "next":
    draft["app"]["command"] = ["node", ".next/standalone/server.js"]
    draft["app"]["env"]["HOSTNAME"] = "127.0.0.1"
    draft["env"]["NODE_COMPILE_CACHE"] = "/tmp/next-cache"
else:
    raise ValueError(app)

# A replay sends the request to the live app and checks its status in the CLI process.
Path("doppel-request.json").write_text(json.dumps({"version": 1, "steps": [request]}, indent=2))
draft["scenarios"]["default"] = {"replay": "doppel-request.json"}

config.write_text(json.dumps(draft, indent=2))
for path in Path(".").glob("doppel*"):
    shutil.copy(path, "/branch")

subprocess.run(["doppel", "snapshot"], check=True)
check = ["doppel", "check", "--control=off", "--code"]
subprocess.run([*check, "."], check=True)
changed = subprocess.run([*check, "/branch", "--json"], stdout=subprocess.PIPE)
Path("/tmp/changed.json").write_bytes(changed.stdout)
report = json.loads(changed.stdout)
assert changed.returncode == 1 and report.get("changed"), report
assert report["base"]["ok"] and report["branch"]["ok"], report
diff = report["diff"]
if app == "rails":
    row, = diff["database"]
    assert row["table"] == "subscribers", row
    assert row["a"]["row"]["email"] == "reader@example.org", row
    assert row["b"]["row"]["email"] == "wrong@example.org", row
elif app == "django":
    row, = diff["database"]
    assert row["table"] == "django_session", row
    assert "You have visited this page 2 times." in json.dumps(diff["responses"]), diff
elif app == "next":
    assert "Principal Software Engineer" in json.dumps(diff["responses"]), diff
else:
    raise ValueError(app)
print("Detected the planted change:", report["summary"]["counts"])
