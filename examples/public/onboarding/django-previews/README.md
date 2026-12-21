# Django setup previews

Doppel [98ca806](https://github.com/LynnfiniteOrg/doppel/commit/98ca806db7fcbb5e6faf39e14932d2c3aa4ee2d4)
proposed `python3 manage.py runserver 127.0.0.1:${DOPPEL_PORT} --noreload`
and SQLite for both projects. django CMS reads a database URL, while
Healthchecks reads a filename.

| Public checkout | Django settings | Database mapping in `config.env` | Full preview |
| --- | --- | --- | --- |
| [django CMS 3814146](https://github.com/django-cms/django-cms/tree/38141464379ea844d7c091e0d8560c11d7389e27) | `cms.tests.settings` | `DATABASE_URL=sqlite:///${DOPPEL_SQLITE_PATH}` | [JSON](django-cms.json) |
| [Healthchecks 628e07b](https://github.com/healthchecks/healthchecks/tree/628e07b5513933d6baa66a007dcc462e839d054a) | `hc.settings` | `DB_NAME=${DOPPEL_SQLITE_PATH}` | [JSON](healthchecks.json) |

- **django CMS** is a reusable package. Its `manage.py` starts a test site,
  even though the repository also contains Node tooling. The draft sets
  `DJANGO_SETTINGS_MODULE` explicitly and uses `migrate --run-syncdb`.
  The test settings allow only `localhost`. Before running the site, allow
  `127.0.0.1` in local settings and choose a working test page.
- **Healthchecks** selects its settings in `manage.py`. The preview lists
  PostgreSQL among the detected databases because of Docker and dependency
  files. The default in `hc/settings.py` is SQLite. Check for a `DB` override
  before using the draft. The draft also enables GitHub and S3 fakes.
  Healthchecks leaves object storage off unless you set `S3_BUCKET`.
  If you enable it, pass only the `host:port` part of `DOPPEL_FAKE_S3_URL`
  to `S3_ENDPOINT` and set `S3_SECURE=False` for the local HTTP fake.
  The pinned MinIO client rejects the full URL in the draft.

Both scans reached the 300-file limit. Review the suggested routes and
environment variables. These previews did not start either app or verify
the suggested readiness paths (`/` and `/health`). See the follow-up
[SQLite verification](sqlite.md) for the commands and results from running
both apps with disposable databases.

## Reproduce a preview

With the above Doppel build on `PATH`, run these commands at the root of
each clean checkout at the linked revision. Name the Healthchecks directory
`healthchecks` to match the project name and database filename in the preview.
Doppel reads the django CMS project name from `package.json`, so its directory
name can vary.

```sh
git rev-parse HEAD
git status --porcelain=v1 --untracked-files=all --ignored
doppel init --dry-run --json | jq '.dir = "<checkout>" | .config_path = "<checkout>/doppel.json"'
git status --porcelain=v1 --untracked-files=all --ignored
```

On Linux amd64, both status checks were empty for each project. The previews
listed `doppel.json`, `doppel-seed.py` and `doppel-scenario.py` as `would_create`.
Only the two absolute paths were redacted.
