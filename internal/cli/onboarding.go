package cli

const configHelp = `doppel init [dir] [--dry-run] [--force] [--config path] [--json]
  Preview with doppel init --dry-run --json, then run doppel init to write the
  draft. Review commands and database wiring before running doppel snapshot.
  --force replaces a valid config and preserves existing scripts.

Minimal SQLite doppel.json for Django (activate a virtual environment first)
{
  "state": {"type": "sqlite", "databases": ["app.db"]},
  "env": {"DB_NAME": "${DOPPEL_SQLITE_PATH}"},
  "snapshot": {"setup": [["python", "manage.py", "migrate", "--noinput"]]},
  "app": {"command": ["python", "manage.py", "runserver", "127.0.0.1:${DOPPEL_PORT}", "--noreload"]},
  "scenarios": {"default": {"command": ["python", "doppel-scenario.py"]}}
}
  Replace DB_NAME with the variable your settings actually read. For a fixed
  path, use a local settings module that sets DATABASES["default"]["NAME"] to
  os.environ["DOPPEL_SQLITE_PATH"] and set DJANGO_SETTINGS_MODULE in env.
  Use the generated scenario or create doppel-scenario.py with these lines
    import os, urllib.request
    with urllib.request.urlopen(os.environ["DOPPEL_APP_URL"] + "/") as r:
        assert r.status == 200

Command inputs (argv arrays, run in the config directory)
  Top-level env applies to all commands. Use ${VAR} in env values or argv.
  SQLite provides DOPPEL_SQLITE_PATH for the first database. Both backends
  provide DOPPEL_STATE_DIR and DOPPEL_FILES_DIR for managed state and files.
  For Postgres use "state": {"type":"postgres","database":"app"} and map
  DATABASE_URL to ${DOPPEL_DATABASE_URL}, or use DOPPEL_PG_HOST, DOPPEL_PG_PORT,
  DOPPEL_PG_USER and DOPPEL_PG_DATABASE.
  snapshot.setup runs offline before app startup. run.setup runs on each fork.
  app.command listens on DOPPEL_PORT with the Python or Node shim, or binds
  DOPPEL_APP_SOCKET directly. app.env applies only to the server.
  snapshot.seed (e.g. [["python","seed.py"]]) runs against the ready app.
  Seed and scenarios.<name>.command receive DOPPEL_APP_URL. Append paths to
  preserve its private prefix, including on redirects. Exit nonzero on failure.
  scenarios.<name>.env applies to that scenario. Use synthetic data only.

doppel snapshot [name] [--replace] [--record] [--config path] [--store dir] [--json]
  See doppel help check for the baseline and comparison workflow.
`

const checkHelp = `doppel check --code dir [--base dir] [--snapshot name] [--scenario name|all]...
  [--parallel N] [--max-concurrent-runs N] [--keep] [--expect file] [--allow-stale]
  [--control[=auto|always|off]] [--config path] [--store dir] [--json | --format markdown]

From an unchanged checkout with a reviewed config (see doppel help config)
  doppel snapshot
  doppel check --code . --json
  doppel check --code . --json
  Verify exit 0, changed=false, base.ok and branch.ok. Read warnings and inspect
  coverage.endpoints.
  A scenario that fails on both sides exits 2. Read base.output and branch.output.
  For multiple scenarios inspect these fields under each scenarios[] entry.
  A passing health probe alone says nothing about the feature under test.

Keep that checkout unchanged. A snapshot saves state, not source code.
Copy the same config and scripts to a second checkout, install dependencies
in both, edit the second checkout and run from the first
  doppel check --code ../candidate --control=auto --json
  --base and --code each load the same config filename (default doppel.json)
  from their own directory. --control=auto repeats base on a difference.

Exit 0 means unchanged or as expected. Exit 1 means changed behavior; inspect
summary and diff, including responses and database writes. With --expect,
check expectations.unexpected and expectations.unmet. Exit 2 means an error,
or a scenario that failed on both sides or gave no reliable comparison.
Use --keep to retain forks for inspection.
`
