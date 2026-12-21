# Verify Django writes to Doppel's SQLite file

Both [pinned projects](README.md) started, built their tables and saved one
synthetic group in a fresh snapshot. Healthchecks uses a filename and django CMS
uses a URL. In both cases, `doppel init` supplied the mapping and startup command.

| Project | Generated environment mapping | Snapshot database | Django |
| --- | --- | --- | --- |
| Healthchecks | `DB_NAME=${DOPPEL_SQLITE_PATH}` | `healthchecks.db` | 6.1.4 |
| django CMS test site | `DATABASE_URL=sqlite:///${DOPPEL_SQLITE_PATH}` | `django-cms.db` | 5.2.20 |

Verified with [Doppel 51e8795](https://github.com/LynnfiniteOrg/doppel/commit/51e8795b1e91ee785bdc93d4fe60edb73a9f445a)
on Linux amd64, Python 3.12.3 and SQLite 3.45.1. The setup instructions came
from the installed CLI and the two apps' documentation.

## Prepare each checkout

Use fresh copies named `healthchecks` and `django-cms` at the linked revisions,
with no local database overrides. From each project root, activate a separate
Python 3.12 virtual environment and install the corresponding dependencies.

- [Healthchecks](https://github.com/healthchecks/healthchecks/blob/628e07b5513933d6baa66a007dcc462e839d054a/README.md) uses `uv pip install -r requirements.txt -r requirements-dev.txt`.
- [django CMS](https://github.com/django-cms/django-cms/blob/38141464379ea844d7c091e0d8560c11d7389e27/docs/contributing/contribute-patch.rst) uses `uv pip install -r test_requirements/django-5.2.txt`.

Run these commands in each checkout with the installed `doppel` on `PATH`.

```sh
doppel help config
doppel init --dry-run --json
doppel init
```

Keep the generated database mapping, migration and server commands. The CMS
migration uses `--run-syncdb` to create tables for apps without migrations.
Set `DJANGO_SETTINGS_MODULE` in the top-level `env` of `doppel.json` so the
standalone seed script also loads the right settings.

- **Healthchecks** — add `"DJANGO_SETTINGS_MODULE": "hc.settings"`.
- **django CMS** — change the value from `cms.tests.settings` to `doppel_settings`
  and create `doppel_settings.py` beside `manage.py` as suggested by `init` to
  allow the loopback host.

```python
from cms.tests.settings import *
ALLOWED_HOSTS = ["127.0.0.1", "localhost"]
```

## Check the database and the running app

Replace the generated `doppel-seed.py` in each checkout with this script.
It checks the destination before writing, reads the group through a separate
read-only SQLite connection and requires an HTTP 200 from the app.

```python
import os
import sqlite3
from pathlib import Path
from urllib.request import urlopen

import django

django.setup()
from django.contrib.auth.models import Group
from django.db import connection

path = Path(os.environ["DOPPEL_SQLITE_PATH"])
if connection.vendor != "sqlite" or not path.samefile(connection.settings_dict["NAME"]):
    raise RuntimeError("Django is using a different database")

Group.objects.create(name="doppel-wiring")
with sqlite3.connect(path.as_uri() + "?mode=ro", uri=True) as db:
    query = "SELECT count(*) FROM auth_group WHERE name = 'doppel-wiring'"
    if db.execute(query).fetchone() != (1,):
        raise RuntimeError("Seed missing from Doppel's SQLite file")

with urlopen(os.environ["DOPPEL_APP_URL"] + "/", timeout=10) as response:
    if response.status != 200:
        raise RuntimeError(f"Unexpected status {response.status}")
```

Use a new temporary store for each snapshot. With `jq` installed, check the
saved row count after the seed finishes.

```sh
store=$(mktemp -d)
doppel snapshot --store "$store" --json > "$store/result.json" &&
  jq -e '.state.type == "sqlite" and .rows.auth_group == 1' "$store/result.json"
```

Both runs returned `true`. The Healthchecks snapshot contained `api_check`
and the CMS snapshot contained `cms_page`. Both served `/` successfully.
This checks database setup and startup. Repeatable comparisons and detecting
a changed response are tracked in [#36](https://github.com/LynnfiniteOrg/doppel/issues/36).
