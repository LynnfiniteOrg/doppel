# Detect a changed Django response

Both [pinned apps](README.md) expose Django's group editor. Rename the seeded
group through the live admin site and check the saved name. Then change only
the confirmation page in a second checkout. The same rename should succeed
on both sides, with exactly one difference in the response body.

## Prepare a disposable login

Follow the [SQLite setup](sqlite.md) through writing `doppel-seed.py` in each
fresh checkout. Keep the virtual environment outside the checkout. For django
CMS only, add this line to `doppel_settings.py` so the server can read the
login created by the seed process across forks.

```python
SESSION_ENGINE = "django.contrib.sessions.backends.db"
```

Append this to the seed in both projects. The test client creates a session
for a synthetic admin with no usable password. Keep the snapshot and reports
private and disposable.

```python
from django.contrib.auth import get_user_model
from django.test import Client

user = get_user_model().objects.create_superuser(
    username="doppel", email="doppel@example.org", password=None
)
Client().force_login(user)
```

Replace `doppel-scenario.py` with the following. Django's popup form returns
the confirmation directly, avoiding a redirect. The fixed CSRF cookie and
matching form value are synthetic test inputs for these local sites only.

```python
import os
from urllib.parse import urlencode
from urllib.request import Request, urlopen

import django

django.setup()
from django.conf import settings
from django.contrib.auth.models import Group
from django.contrib.sessions.models import Session
from django.urls import reverse

group = Group.objects.get(name="doppel-wiring")
path = reverse("admin:auth_group_change", args=[group.pk])
session = Session.objects.get().session_key
csrf = "a" * 32
cookies = f"{settings.SESSION_COOKIE_NAME}={session}; {settings.CSRF_COOKIE_NAME}={csrf}"
data = urlencode({"name": "doppel-verified", "_popup": "1", "csrfmiddlewaretoken": csrf})
request = Request(os.environ["DOPPEL_APP_URL"] + path, data.encode(), {"Cookie": cookies})
with urlopen(request, timeout=10) as response:
    if response.status != 200 or b"doppel-verified" not in response.read():
        raise RuntimeError("Missing group change confirmation")
group.refresh_from_db()
if group.name != "doppel-verified":
    raise RuntimeError("Group was not renamed")
```

## Compare fresh forks

Run these blocks in the same shell from each original checkout with its
environment active and `jq` installed. Each check starts two fresh forks
from the snapshot. Disable automatic noise filtering so variation between
runs stays visible.

Matching failures can exit 0. Check both sides for a successful scenario,
exactly one POST to the group editor, HTTP 200 and the expected writes.
The helper checks each table by name and counts inserts, updates and deletes.

```sh
templates=templates
endpoint=/admin/auth/group/:id/change/
inserts='["accounts_profile", "django_admin_log"]'
if [ -d cms/test_utils/project/templates ]; then
  templates=cms/test_utils/project/templates
  endpoint=/en/admin/auth/group/:id/change/
  inserts='["cms_placeholder", "cms_usersettings", "django_admin_log"]'
fi

verify_runs() {
  jq -e --arg path "$endpoint" --argjson inserts "$inserts" '
    all((.base, .branch);
      .ok and .coverage.endpoints == [
        {method: "POST", path: $path, count: 1, statuses: [200]}
      ] and
      (.coverage.tables | map([.name, .inserts, .updates, .deletes]) | sort) ==
      ([["auth_group", 0, 1, 0]] + ($inserts | map([., 1, 0, 0])) | sort)
    )
  ' "$1"
}

baseline() {
  doppel check --store "$store" --code . --control=off --json > "$1" &&
    verify_runs "$1" && jq -e '.changed == false' "$1"
}

store=$(mktemp -d) &&
  doppel snapshot --store "$store" --json > "$store/snapshot.json" &&
  jq -e '.state.type == "sqlite" and .rows.auth_group == 1 and .rows.django_session == 1' "$store/snapshot.json" &&
  baseline "$store/first.json" &&
  baseline "$store/second.json"
```

Both checks should exit 0. Continue only if all five assertions print
`true`. If a check fails, inspect
`.base` and `.branch` in its report, especially `ok`, `coverage.endpoints` and
`coverage.tables`. Failed setup or an empty request list leaves the check
incomplete.

## Change only the confirmation

Keep the original checkout and snapshot. Copy the configured project and add
a group-specific template that includes the original page and appends an HTML
comment. Run the comparison from the original directory.

```sh
candidate=$(mktemp -d) &&
  cp -a . "$candidate/" &&
  target="$candidate/$templates/admin/auth/group" &&
  mkdir -p "$target" &&
  printf '%s\n' '{% include "admin/popup_response.html" %}<!-- Group saved -->' > "$target/popup_response.html"

rc=0
doppel check --store "$store" --code "$candidate" --control=off --json > "$store/changed.json" || rc=$?
test "$rc" = 1 && verify_runs "$store/changed.json" && jq -e '
  .changed and .summary.counts == {responses: 1}
  and (.diff.responses[0] | .a.status == 200 and .b.status == 200
       and .b.response == (.a.response + "<!-- Group saved -->\n"))
' "$store/changed.json"
```

Expect two `true` results. Exit 1 alone could signal an unrelated difference.
Inspect `.summary` and `.diff` for anything unexpected. Exit 2 means the check
errored.

## Observed results

Verified with [Doppel 0e0c6cf](https://github.com/LynnfiniteOrg/doppel/commit/0e0c6cf0f19bee222f3403c2f5b75d80b2b49ba5)
on Linux amd64 with Python 3.12.3, SQLite 3.45.1 and the [Django versions
used for setup](sqlite.md). Both unchanged checks agreed for each project.
The candidate changed only the response. These counts are per fork, excluding
readiness and seed requests. Table coverage reports writes and omits read-only access.

| Project | Requests per fork | Updated once | One insert each |
| --- | --- | --- | --- |
| Healthchecks | 1 POST `/admin/auth/group/1/change/` → 200 | `auth_group` | `accounts_profile`, `django_admin_log` |
| django CMS | 1 POST `/en/admin/auth/group/1/change/` → 200 | `auth_group` | `cms_placeholder`, `cms_usersettings`, `django_admin_log` |

Coverage displays the group ID as `:id`. The response diff shows the actual ID.
