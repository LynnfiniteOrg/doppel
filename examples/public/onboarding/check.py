"""Run inside the disposable example image, with /base as the working directory."""

import json
import os
from pathlib import Path
import shutil
import subprocess

app = os.environ["APP"]
subprocess.run(["doppel", "init"], check=True)
config = Path("doppel.json")
draft = json.loads(config.read_text())

if app == "rails":
    draft["env"].update(
        RAILS_ENV="test",
        DISABLE_BOOTSNAP="1",
        RUBYOPT="-rbundler/setup -rzeitwerk -rdoppel_shim",
    )
    draft["app"]["command"] = ["bundle", "exec", "puma", "-C", "-", "-b", "unix://${DOPPEL_APP_SOCKET}"]
    draft["app"]["ready"]["path"] = "/up"
    draft["snapshot"]["setup"].append([
        "bundle", "exec", "rails", "runner", 'Product.create!(name: "Doppel", inventory_count: 0)'
    ])
    Path("doppel-scenario.rb").write_text("""\
require "net/http"
url = URI(ENV.fetch("DOPPEL_APP_URL") + "/products/1/subscribers")
response = Net::HTTP.post_form(url, "subscriber[email]" => "reader@example.org")
abort "Unexpected status #{response.code}" unless response.code == "302"
""")
elif app == "django":
    # The home page counts visits. Use the book list for readiness and skip the seed probe.
    draft["app"]["ready"]["path"] = "/catalog/books/"
    del draft["snapshot"]["seed"]
    Path("doppel-scenario.py").write_text("""\
import os
from urllib.request import urlopen

with urlopen(os.environ["DOPPEL_APP_URL"] + "/catalog/") as response:
    assert response.status == 200
""")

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
