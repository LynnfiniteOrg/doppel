# CLI reference

```sh
doppel [global flags] <command> [args]
# init | snapshot | fork | pool | run | diff | check | list | rm | prune | scenario | dashboard | ui | version
```
```

Global flags: `--config path` (default: nearest `doppel.json` upward), `--store dir` (default: `.doppel` beside config), `--json` (JSON stdout, including errors), `--format markdown` (`diff` and `check` only; mutually exclusive with `--json`). Store commands run inside `runtime.image` when configured ([runtime setup](runtime.md)).

Exit codes: `0` success (with `--expect`: only expected changes), `1` scenario failed (`run`) or forks differ / unexpected behavior, `2` error, or a `check` whose [scenario gave no trustworthy comparison](#check).

## Errors

With `--json`, errors emit `{"error":{"code":"...","message":"..."}}` on stdout; failures after partial work include `"run"` (`run`), `"removed"` (`rm`), `"prune"` (`prune`), or `"check"` (`check`).

| Code | Meaning |
|---|---|
| `usage` | Unknown command, unknown flag, or wrong argument count. |
| `config_not_found`, `config_invalid` | Missing or invalid `doppel.json`. |
| `invalid_name` | Name must be 1–64 chars `[A-Za-z0-9._-]`, start with letter/digit, not end with `.`, and not be a Windows reserved device name. |
| `snapshot_exists`, `snapshot_not_found` | Named snapshot already exists (`snapshot` without `--replace`) or does not exist. |
| `fork_exists`, `fork_not_found` | Named fork already exists or does not exist. |
| `fork_busy` | Another process holds the fork lock, or an open file prevented removal on Windows. |
| `fork_files_left` | Fork name was freed, but some files could not be deleted. |
| `state_mismatch` | `--code` uses a different `state.type` than the fork. |
| `scenario_required`, `scenario_not_found`, `scenario_invalid`, `scenario_export_failed` | Multiple scenarios exist with none named, named scenario missing, replay file invalid, or capture lacked exportable app traffic. |
| `setup_failed`, `seed_failed`, `run_setup_failed` | A `snapshot.setup`, `snapshot.seed`, or `run.setup` command exited non-zero. |
| `outside_link` | A link in the snapshot's or fork's data leads out of it, so forks would share what it leads to. [Copy the data in the setup](config.md#copy-data-in-the-setup-dont-link-to-it) instead. |
| `app_exited`, `app_not_ready`, `app_port_taken` | App exited early, missed readiness signal, or failed port bind. |
| `app_requires_isolation` | Host app bound exposed TCP instead of `DOPPEL_APP_SOCKET`; set `runtime.image`. |
| `runtime_unavailable` | Docker daemon, `runtime.image`, or bind mounts unavailable. |
| `scenario_timeout` | Scenario exceeded its configured timeout. |
| `scenario_failed` | `check`: the scenario failed on both sides, so there was no working run to compare. |
| `control_failed` | `check`: base and branch differed, and the scenario ended differently in the control run, so the differences can't be trusted. |
| `fork_not_run` | `diff` target fork has no completed run. |
| `snapshot_changed` | Original snapshot build of a fork is unavailable. |
| `snapshot_recovery_failed` | Interrupted snapshot publication failed recovery; manual inspection needed. |
| `snapshot_busy` | Snapshot or pool warm lock timed out after 10 minutes, or a pool claim lock timed out after 30s. |
| `snapshot_stale` | Recorded HTTP snapshot is stale; rebuild with `snapshot --replace --record` or pass `check --allow-stale`. |
| `concurrency_busy` | All configured concurrent run slots stayed busy with no turnover for 10 minutes. |
| `state_missing` | Snapshot or fork state directory is missing. |
| `expect_not_found`, `expect_invalid` | `--expect` file missing, unreadable, invalid JSON, or has unknown keys. |
| `init_exists` | `doppel init` found an existing config file without `--force` or `--dry-run`. |
| `error` | Any other failure. |

## Snapshot staleness fields

`stale` (`false`, `true`, `"unknown"`) and `stale_inputs` (`[{kind, name, change}]`) compare snapshot inputs against the `--config` project (`check` aggregates across scenarios).

## init

Run `doppel help config` for a minimal Django/SQLite config and the inputs to
setup, seed and scenario commands. `doppel help check` walks through a first comparison.

`doppel init [dir] [--dry-run] [--force]` inspects a project repository (default `.`) and drafts a
validated `doppel.json` plus starter seed and scenario stubs when none are detected. It reports
what was detected (runtime, language, package manager, frameworks, databases/ORMs, third-party
services/SDKs, env var names, existing scripts, readiness path) and what still requires manual
wiring.

Inspection is strictly offline and secret-safe: it reads only key names from `.env` (never secret
values) and checks sample env files only for connection-scheme hints. Without `--force`, `init`
refuses to overwrite an existing config file (`init_exists`) before creating or modifying anything,
and preserves any existing seed/scenario files (including `doppel-seed.*`, `doppel-scenario.*`,
and `doppel/{seed,scenario}/main.go` across `--force` re-runs). `--dry-run` previews the plan and
reports `would_create`, `would_overwrite`, or `would_skip` actions without writing files.
`--config path` must reside in the inspected directory and cannot collide with a generated stub or an
existing project file (`.git`, manifests, source files, or script-referenced files). With
`--force`, an existing destination is overwritten only if it already parses as a valid doppel config
(`usage` error otherwise). Traversal through symlinks or collisions with existing directories are
rejected with `usage` before any file is written.

### Django projects

Activate the project's Python environment and install the app or test dependencies.
When a root `manage.py` identifies Django, `init` prefers it over frontend scripts.
It follows a literal `DJANGO_SETTINGS_MODULE` before the bounded source scan, without
running Python. It can recognize a literal default database, a SQLite `NAME` read
from the environment, and simple `dj_database_url.config` defaults. An optional
Postgres driver can still appear in `detected.databases`. Check `config.state.type`
and `config.env` in `doppel init --dry-run --json` for the actual draft.

Review settings imports, conditional overrides and environment selectors manually.
For a fixed SQLite path, create the local settings module described by `init` in both
checkouts before migrating. Confirm the database points to `DOPPEL_SQLITE_PATH`.
For a reusable package, identify its demo or test site, check how it creates tables,
allow `127.0.0.1` in local settings and choose an actual route for the seed and
scenario. A test site with migrations disabled can use `python -m django migrate
--run-syncdb --noinput` with `DJANGO_SETTINGS_MODULE` set. A readiness probe accepts
HTTP responses below 500, including 400 and 404. The generated Django scenario
flags HTTP errors so a bad host or missing route is visible. Other Python starter
scenarios accept responses below 500 like the seed probe. Check both run results
and the recorded statuses before treating a match as a successful baseline.

Compare the [django CMS and Healthchecks previews](../examples/public/onboarding/django-previews/README.md)
to see how each project passes its SQLite database location to Django.

### Init JSON fields

| Field | Type | Meaning |
|---|---|---|
| `dir` | string | Absolute directory path inspected. |
| `config_path` | string | Target config file path. |
| `dry_run` | bool | True when `--dry-run` previewed without writing. |
| `detected` | object | Detected project info: `name`, `runtime`, `language`, `package_manager`, `frameworks`, `databases` (`type`, `orm`, `evidence`), `services` (`name`, `fake`, `evidence`), `env_vars` (`name`, `wired_to`, `source`), `scripts`, and `ready_path`. |
| `files` | list | Planned or written files: `{ "path", "kind" ("config" \| "seed" \| "scenario"), "action" ("created" \| "overwritten" \| "skipped" \| "would_create" \| "would_overwrite" \| "would_skip") }`. |
| `config` | object | The drafted `doppel.json` object, validated against config rules. |
| `manual_steps` | list | Ordered follow-up wiring steps for the user or agent. |
| `warnings` | list | Non-fatal notes, such as preserved existing stub files. |

## snapshot

`doppel snapshot [name] [--replace] [--record] [--json]` (default name `base`). Boots state, runs `snapshot.setup`, starts app, runs `snapshot.seed` (which may query `${DOPPEL_APP_URL}/_doppel/inbox` and `/_doppel/wait`), stops cleanly, and saves snapshot state, input fingerprint, and `disk_bytes` (warming `pool.size` if positive). `--record` puts `fakes.http.*` online once to capture cassettes; `--replace` preserves existing forks' original baselines.

## fork

Seed logs stay in the snapshot's `logs/` directory. Each fork records its own run logs. This leaves application files and directories named `logs` inside the saved state intact.

`doppel fork <snapshot> <fork> [--json]`. Claims a compatible pre-warmed entry from `forks/.pool/<snapshot>/` (`pooled: true`) when available, or clones snapshot state/files/fake state via CoW (`clonefile` / `FICLONE`) or parallel copy; reports `disk_bytes`, `initial_disk_bytes`, and `delta_bytes`.

When a snapshot has pre-warmed entries in `forks/.pool/<snapshot>/`, `fork` claims one atomically via `rename` instead of cloning from scratch (unless `DOPPEL_CLONE=copy` requires a copy and the entry wasn't created with `copy`, or the snapshot inputs are stale). Both direct cloning and pool warming omit snapshot-only caches (`files.manifest.json`, `state.dump.json.gz`) and transient Postgres runtime files (such as `postmaster.pid`, `pg_stat_tmp/*`, `pgsql_tmp/*`).

## pool

Manages store-local pre-warmed forks built from the current snapshot build so concurrent `fork` and `check` commands can check out forks in milliseconds even on filesystems without copy-on-write reflinks.

`pool.size` in `doppel.json`, `DOPPEL_POOL_SIZE`, or `--size` sets the target ready count (`0..64`). Completed `snapshot` builds automatically warm the pool when `pool.size` or `DOPPEL_POOL_SIZE` is positive; input edits, `snapshot --replace`, and `rm --snapshot` automatically invalidate outdated pool entries.

- `doppel pool status [--snapshot name]`: inspects ready and stale pool counts and disk usage (all snapshots if `--snapshot` is omitted).
- `doppel pool warm [--snapshot name] [--size N]`: warms the snapshot's pool up to `--size` (defaulting to configured `pool.size` / `DOPPEL_POOL_SIZE` and snapshot `base`), trimming excess entries when `--size` is smaller or failing with `snapshot_stale` (after clearing stale entries) if snapshot inputs changed.
- `doppel pool clear [--snapshot name]`: removes warmed pool entries via `forks/.trash` for `--snapshot`, or all snapshots if omitted.

| Command | Field | Type | Meaning |
|---|---|---|---|
| `pool status` | `pool` | list | Status entries per snapshot: `snapshot`, `target`, `ready`, `stale_entries` (includes outdated builds, stale-input pools, and non-`copy` entries when `DOPPEL_CLONE=copy` is set; non-`copy` entries remain in the pool for default CoW callers until `doppel pool clear`), `disk_bytes`, plus optional `stale` and `stale_inputs`. |
| `pool warm` | `snapshot`, `target`, `created`, `ready`, `invalidated`, `method`, `disk_bytes`, `duration_ms` | | Target count, newly warmed entries, remaining ready count, stale/excess entries cleared, clone method, pool disk bytes and wall duration. |
| `pool clear` | `snapshots`, `removed`, `freed_bytes` | | Snapshots cleared, entries removed and bytes freed. |

## run

`doppel run <fork> [--scenario name] [--code dir] [--max-concurrent-runs N] [--format text|markdown] [--json]`. Boots the app (running `run.setup` first if configured) against `<fork>`'s persistent state, runs the scenario, records DB changes, file changes, fake calls, app responses, blocked hosts, exercise `coverage` (`endpoints`, `tables_observed`, `tables`, `untouched_tables`, `fakes`, `unused_fakes`), and `cost` (`clone_method`, `pooled`, disk bytes, phase `timings`). `--max-concurrent-runs N` (`0..256`, `0` disables) overrides `DOPPEL_MAX_CONCURRENT_RUNS` and `limits.max_concurrent_runs`. Stray unauthenticated probes are excluded from `calls` and diffs. Repeated runs on one fork accumulate state.

### Proxy control endpoints (`/_doppel/inbox` and `/_doppel/wait`)

Seed and scenario commands may query doppel's unrecorded proxy endpoints directly on
`${DOPPEL_APP_URL}`. Neither endpoint forwards to the app or appears in `calls.jsonl`.

#### `GET ${DOPPEL_APP_URL}/_doppel/inbox`

Accepts query parameters `kind` (`email`, `sms`, `webhook`, `slack`), `service`, `to`, `channel`,
`subject`, `event`, `url`, `text` and non-negative integer `after`. Settles in-flight work before
reading and returns raw unnormalized delivered payloads in recording order (`webhooks` includes only
`2xx` deliveries; see [live inbox](config.md#the-live-inbox-endpoint)).

- **`200 OK`**: `{"items": [{"index": 1, "kind": "email", "service": "mail", "item": {...}}], "total": 1}`. `items` is always a JSON array (`[]` when empty); `total` is the total number of captured inbox items before filtering.
- **`400 Bad Request`**: `{"error": "..."}` on unknown parameter, invalid `kind` or invalid `after`.
- **`405 Method Not Allowed`**: `{"error": "method not allowed"}` (with `Allow: GET`) on non-GET requests.

#### `${DOPPEL_APP_URL}/_doppel/wait`

Accepts any HTTP method and optional `timeout` duration (`> 0s` and `<= 10m`, default `app.idle.timeout`).
Supports idle waits (no `for`), inbox waits (`for=inbox|email|sms|webhook|slack`, inbox filters,
and positive integer `count`), and read-only SQL predicate waits (`for=SELECT ...`, `for=WITH ...`,
or `for=sql&query=...` with optional `db` naming a SQLite file/stem or the Postgres database):

- **Idle mode `200 OK`**: `{"idle": true}` (`504 Gateway Timeout`: `{"idle": false, "pending": [...]}`).
- **Inbox mode `200 OK`**: `{"matched": true, "idle": true|false, "items": [...], "total": N}` (`"pending": [...]` present if `!idle` and pending items remain; settles in-flight fake calls, in-flight scenario requests to the app, and—when `app.idle.wait` is enabled—the app idle monitor). On timeout (`504`): `{"matched": false, "idle": false, "items": [...], "total": N, "error": "timed out waiting for inbox match"}`.
- **SQL predicate mode `200 OK`**: `{"matched": true, "idle": true|false}` (`"pending": [...]` present if `!idle` and pending items remain; settles the same in-flight work as inbox mode; 1-column queries match if any row is truthy, multi-column queries match on any row). On timeout (`504`): `{"matched": false, "idle": false, "error": "timed out waiting for state predicate"}`.
- **Timeout `pending` values**: `"timed out waiting for in-flight requests"` (fakes), `"timed out waiting for in-flight app requests"` (scenario requests still in flight through the proxy), `"timed out waiting for app to become idle"` (deadline expired before polling app monitor), or pending work descriptions reported by the app shim (such as `incoming request ...` or `setTimeout ...`).
- **`400 Bad Request` / `500 Internal Server Error` / `501 Not Implemented`**: `{"error": "..."}` for invalid parameters, non-`SELECT`/`WITH` or multi-statement/write SQL, unknown `db`, unavailable handler or database error.

## diff

`doppel diff <a> <b> [--control c] [--expect file.json] [--format text|markdown] [--json]`. Compares what `a` and `b` changed relative to their snapshot baselines across `setup`, `database`, `files`, `calls`, `emails`, `sms`, fake-declared sections, `responses`, and `blocked`, emitting a deterministic ranked `summary` (`total`, `counts`, top 10 items in `top`, `omitted`) and optional operational `cost` telemetry (`clone_method`, `pooled`, disk bytes, `peak_disk_bytes`, excluded from `equal`). When `control` is given (a second run on `a`'s code), fields differing between `a` and `control` are learned as `noise` (`<noise>`) and ignored in comparison. `notes` lists facts that aren't differences, such as [two Stripe API versions](fakes/stripe.md#api-versions).

### Reading saved state

Each fork uses the exact snapshot build it came from. On large SQLite databases, doppel can compare table pages and overflow data to locate rows that might have changed. SQLite reads those rows. For each database with committed changes in a write-ahead log, doppel can ask SQLite to checkpoint a private copy before comparing pages. With an empty or header-only log, doppel reads the database directly only when the shared memory file (`-shm`) is absent. Otherwise doppel falls back to a full read because another process may still have the database open. This leaves the original database and its sidecars untouched. Tables without a suitable primary key use a full read. Different schemas, unresolved journals and unsupported database layouts can also trigger a full read.

After a first run, doppel can save the fork's database changes in `state.delta.json.gz` for a later `diff`. This applies to standalone runs and `check --keep` when a suitable baseline and final state are available. SQLite requires a run without `run.setup`. Postgres can include setup changes when it captures the final state before shutdown and has a valid snapshot dump. The cache has owner-only permissions on Unix and a 4 MiB uncompressed limit. It can contain row values. A second run invalidates it. Calls and files are still read from the saved forks during `diff`.

Before reusing the changes, doppel checks the snapshot and fork identities, state settings, relevant Postgres environment variables and both state directories. For Postgres it checks file names, sizes and modification times, as with the snapshot dump. For SQLite it also hashes the file contents and limits this cache to state directories up to 64 MiB each. A missing, unreadable or stale cache triggers a database read. If you manually restore a Postgres cluster while preserving file metadata, remove the affected snapshot dump and fork change caches first.

An older Postgres snapshot may lack `state.dump.json.gz`. An eligible first `run` or `check --keep` can create it from a disposable copy, without reseeding or starting the original cluster. Ordinary scalar enums with the built-in output function are supported. Custom casts, domains and arrays of user-defined enums still take the full read path. An existing unreadable or stale dump is left alone.

For older saved forks missing `state.delta.json.gz`, a standalone `diff` can save verified changes after the first read. This requires one successful run, a recorded disk size, and either a supported SQLite page comparison without setup or verified Postgres reads of the snapshot and fork. For Postgres, the cache can include a setup summary bound to the exact bytes of the setup baseline. This leaves the snapshot and database files unchanged. Concurrent readers publish at most one complete cache file. If the cache cannot be written or the filesystem lacks hard links, the comparison continues without saving a cache.

See [performance benchmarks](performance.md) to compare a fresh check with a saved-fork diff.

### Line diffs of text values

Text files (`.txt`, `.json`, `.md`, `.html`, `.xml`, `.csv`, `.log`, `.yml`, etc. under 1 MiB) and differing string fields (`>= 1 KiB` or multiline) emit unified diffs (`text`) when small enough; large or binary payloads are summarized by size and SHA-256 (`omitted`).

### Sections fakes declare

Built-in fakes may declare dedicated diff sections spliced between `sms` and `responses` (currently `push` from `fcm`/`webpush`, `messages` from `slack`, and `webhooks` from `webhooks`). Empty sections are omitted.

### Expected changes

`--expect file.json` classifies differences into `expected`, `unexpected`, and `unmet` (`as_expected` determines exit code `0` vs `1`). Save a completed `diff --json` or `check --json` output as a baseline approval, or write narrow `expect` rules:

```json
{
  "expect": [
    {
      "id": "slot-stays-booked",
      "section": "database",
      "match": {
        "table": "slots", "key": {"id": 42}, "column": "status",
        "a": null, "b": {"from": "open", "to": "booked"}
      }
    },
    {
      "id": "skip-refund",
      "section": "calls",
      "match": {
        "change": "only_in_a",
        "a": {"service": "stripe", "kind": "request", "method": "POST", "path": "/v1/refunds"},
        "b": null
      }
    }
  ]
}
```

- **Exact sections** (`database`, `setup`, `files`, `scenario`): `match` must state exact values (`row`/`columns` or `{table, key, column, a, b}` for keyed updates). `files` includes S3 object paths `s3://bucket/key`, unfinished multipart paths `s3-upload://bucket/key/<uploadId>` and `/part/<N>`, plus optional `etag`/`checksum`/`metadata`.
- **Subset sections** (`calls`, `responses`, `blocked`, `emails`, `sms`, or fake-declared sections): sides require identity keys and treat nested objects as subsets while requiring scalars/arrays and changed `fields` to match exactly. Required keys: `calls` (`service`, `kind`, `method`, `path`, plus `request.<event_field>` for webhooks: `type` Stripe, `event_type` Paddle/PayPal, `MessageStatus` SMS, `recipient` Mailgun, `to` SendGrid, `OriginalRecipient` Postmark); `responses` (`method`, `path`); `blocked` (`method`, `host`); `emails` (`to` list, `subject`; optional `not_sent_to` list and other email fields); `sms` (`To`); declared sections (per fake page).
- **Ambiguity & scoping:** A hand-written rule matching more distinct findings than `count` (default `1`) fails as ambiguous. `scenario` scopes a rule in multi-scenario `check`; a saved multi-scenario `check` approves each scenario independently. Scenario exit-code changes (`{a:{ok,exit_code},b:{ok,exit_code}}`) require explicit approval.
- **Same-second differences:** A difference that `check` found only [with the clock standing still](config.md#requests-in-the-same-second) needs `"clock": "still"` in its `match`. A rule without `clock` covers only the usual runs, and saved reports keep the two apart by themselves.
- Give `--expect` once; with `runtime.image`, the validated file mounts read-only.

### Logins and secrets in reports

The text and Markdown reports of `run`, `diff` and `check`, and **Copy Markdown** in `doppel ui`, print a label such as `[token 1]`, `[session 1]`, `[password 1]` or `[secret 1]` in place of a login token, password, login cookie, API secret or private key. The same value has the same label everywhere in one report, and two values never share one, so you can still see that a token changed, appeared, vanished or went to the wrong person. `[token 1, spelling 2]` is the same token written another way, for example URL-encoded. If your app's own data contains `[token 1]`, that number isn't used.

A value is hidden when:

- **Its name says so.** The name ends in `token`, `password`, `passwd`, `pwd`, `passphrase`, `jwt`, `otp` or `authorization` (`accessToken`, `user[password]` and `csrf-token` count), in `secret`, `api_key`, `secret_key` or `private_key`, in `password` or `token` followed by `hash` or `digest`, or is a login session's: `session`, `sid`, `session_id`, `session_key`, or `id` in a `sessions` table. Names count in JSON, forms, links, columns, headers, HTML inputs and text such as `name=value`. Session values need 12 characters with a digit or mixed case.
- **It is the text of a private key** between its `BEGIN` and `END` lines, also when escaped, cut short or spread over a line diff. A diff that shows only the middle of a key can't be told from one of a certificate, so two or more such lines in a row are hidden there too.
- **Its form says so.** What follows `Bearer` or `Basic`, a JWT, the password in `https://user:password@host`, and cookies with a login's name or a long random value.
- **It is one of those values again** elsewhere in the report, standing by itself. This needs 12 characters with a digit or mixed case.

Everything else stays visible: names, cookie attributes, ids, order numbers, file hashes, empty and null values, `max_tokens`, `nextPageToken`, Stripe checkout ids, publishable keys (`pk_…`), public keys, certificates and key ids. **A report can still hold sensitive values**, such as a code in a sentence, a token or secret without a name, or a number used as a password. Read it before you share it. A message such as `password: required` can lose its last word.

`--json`, stored results, the dashboard and error messages on stderr keep every value. Copy values for an `--expect` file from `--json`.

### Markdown reports

`--format markdown` emits deterministic PR-ready Markdown (mutually exclusive with `--json`): `run --format markdown` renders the run verdict (or `**Run incomplete (`<code>`).**`), scenario exit code, recorded calls, warnings, and **Coverage**; `diff` and `check` start with **Same behavior.** / **Behavior changed.**, followed by ranked **Summary** (when changes exist without `--expect`), database/setup/files/calls/emails/sms/responses/blocked sections, and **Coverage** (when non-empty). `check` also names [blocked hosts](config.md#blocked-hosts).

## check

From the unchanged checkout, run `doppel snapshot` and then `doppel check --code . --json`
twice. Look for exit 0, `changed: false`, no surprising `warnings`, and the intended
paths and statuses in `coverage.endpoints`. For several scenarios inspect each entry in `scenarios`.

A snapshot preserves state. Keep the original source checkout and run
`doppel check --code ../candidate --control=auto --json` from it after editing the other
checkout. Both `--base` and `--code` load the config by the same filename, including
when `--config` selects a custom name. Copy the config and referenced scripts into
both directories and install dependencies in both. Inspect `summary` and `diff` for
changes. With `--expect`, inspect `expectations.unexpected` and `expectations.unmet`.

`doppel check --code dir [--base dir] [--snapshot name] [--scenario s|all]... [--parallel N] [--max-concurrent-runs N] [--keep] [--expect file.json] [--allow-stale] [--control[=auto|always|off]] [--format text|markdown] [--json]`. Auto-rebuilds stale snapshots unless `--allow-stale` is set (fails on stale `--record` HTTP cassettes without `--allow-stale`), creates/claims isolated forks, runs base and branch code, runs both again [with the clock standing still](config.md#requests-in-the-same-second) unless `clock_step` is set, and diffs them (reporting top-level & per-scenario `summary`, `coverage`, and `cost`). With `DOPPEL_EPHEMERAL_DIR` set, SQLite forks of a check without `--keep` can live in that directory instead of the store ([RAM-backed check forks](performance.md#ram-backed-check-forks)). Exit `0` unchanged/as expected, `1` behavior changed/unexpected, `2` failure.

**When a scenario fails.** A run fails when the scenario's exit code isn't the expected one (0, or [`exit_code`](config.md#a-scenario-that-should-fail)) or the app dies during it.

| What happened | Exit | Reported as |
|---|---|---|
| Failed on both sides, even with different exit codes | `2` | `scenario_failed`. The text report prints both outputs. With `--json` they are in `check.scenarios[].base.output` and `.branch.output`. |
| Failed only in the branch | `1` | A `scenario` difference |
| Failed only in base | `1` | A `scenario` difference and a warning. This is normal when the branch fixes what the scenario tests. |
| Base and control ended differently, and base and branch differ | `2` | `control_failed`, with every difference found and nothing ignored as noise |
| Base and control ended differently, but base and branch match | `0` | A warning |
| Every response from the app was an error (400 or above) on both sides | `0` | A warning with the first request, because a script can test errors on purpose. A `replay` lists the statuses it expects, so it gets none. |
| Requests were sent, but none reached the app on either side | `0` | A warning that their URLs left out the path in `DOPPEL_APP_URL` |
| Neither side got through [with the clock standing still](config.md#requests-in-the-same-second), or a run there took too long | unchanged | A warning that same-second bugs were not tested |
| The app or setup broke on one side only, with the clock standing still | `2`, or `1` if the normal runs differ | The error, or a warning beside the difference |
| Requests with one login worked, then got `401` on both sides | `0` | A warning that the [login may have expired](config.md#a-clock-that-steps) |

`--expect` can approve a `scenario` difference, but never `scenario_failed` or `control_failed`. With several scenarios, one that couldn't be compared makes the whole check exit `2`, and the others keep their own results. `doppel diff` compares whatever the saved forks hold, so it only warns when a fork's scenario failed.

Each scenario checks the project inputs again when comparing its forks. If setup changes a tracked input such as a lockfile, the scenario diff can report a stale snapshot even when the check started with a fresh one.

The `peak_disk_bytes` value is an estimate. Concurrent samples may share an in-progress directory scan and miss short-lived writes.

### Several scenarios

Pass `--scenario s1 --scenario s2` or `--scenario all` (with `--parallel N`) to check multiple scenarios in parallel on dedicated forks. Scenarios present only on `--code` warn instead of failing.

### Requests that overlap

A page often loads several files at once, and they can finish in any order. `check` and `diff` ignore the order of two responses unless one finished before the other started on one side and the reverse happened on the other. No control run is needed. Changed, missing and extra responses are still reported, and so are requests sent one after another in a new order. The exception is the same request sent several times at once with different responses, such as two users loading `/me`. Doppel can't tell those requests apart, so it compares them in the order they finished, and a different finish order counts as a difference. Have the scenario send them one after another.

If requests ran one after another on one side and overlapped on the other, their order is ignored too. Outbound calls, emails and SMS are still compared in recorded order. With a control run, so are event streams and Socket.IO messages, and an ordinary response that finishes before a stream on one side and after it on the other can still count as a difference.

Overlapping requests can also change the times rows are saved with. `check` still reports those rows and exits 1, because a real bug can look the same. The diff's `warnings` then say `possible timing difference` and name the table. A request that stays open for a long time, such as an event stream, overlaps everything sent meanwhile, so the warning then says little.

Runs recorded by older versions have no timing, so `diff` compares their responses in recorded order. For those runs, a control can still show that static assets arrive in any order.

### Control

`--control` defaults to `off` (bare `--control` means `always`):
- `auto`: re-runs base as a control only when the initial diff finds differences.
- `always`: always runs a control fork.
- `off`: skips control runs.
Note: control runs cannot detect noise in `only_in_b` items that lack a counterpart in `a`.

When requests overlap, the control can save the same values in another order, for example with two rows' IDs swapped. That order is ignored only if the branch saved exactly the same values too. Otherwise the check reports the difference. This includes unchanged code whose columns change order separately, such as a start rank and a finish rank in the same row. Times saved while the requests overlapped are still ignored as noise when the control saved different ones.

With a control run, doppel can compare Engine.IO polling packets and server-sent events individually. It reports volatile session IDs, keepalives, and ordering noise in `noise`. A reordered event stream must follow the base or control order. The comparison preserves SSE connection boundaries when base and control agree on the connection count. It also checks stable portions of variable event IDs and distinguishes repeated IDs from distinct IDs. Engine.IO packets with duplicate JSON keys fall back to the recorded HTTP exchange. For valid JSON objects, the order of keys does not affect equality. Use `--control=off` to compare the recorded HTTP exchanges directly.

## list

`doppel list [--json]` (alias `ls`). Lists snapshots, forks, and optional `pool` entries (`PoolStatus`) with backend, counts, timestamps, disk usage, and staleness.

## rm

`doppel rm <fork>... [--json]` or `doppel rm --snapshot <name> [--json]`. Removes forks (checking locks, trashing atomically, retrying transient Windows open-handle errors) or removes a snapshot build. Removing the original snapshot build of an existing fork blocks later `diff` unless rebuilt.

## prune

`doppel prune --older-than <dur> [--dry-run] [--json]`. Deletes unused forks older than `<dur>` (e.g. `7d`, `12h`), skipping busy forks. With `DOPPEL_EPHEMERAL_DIR` set, it also deletes check forks there that a killed doppel process left behind.

## version

`doppel version [--json]`. Prints the CLI version (`{"version":"..."}`).

## scenario

`doppel scenario --from calls.jsonl --out scenario.json [--json]`. Exports retained `app` traffic into a version-1 replay file with inferred path/JSON response bindings (`0600`, refuses overwrite; strip any sensitive captured tokens before committing).

## dashboard

`doppel dashboard [--listen 127.0.0.1:7845] [--root dir ...] [--store dir] [--json]`. Serves the read-only local dashboard until interrupted (see [dashboard.md](dashboard.md)).

## ui

`doppel ui [--listen 127.0.0.1:7846] [--config path] [--store dir] [--json]`. Serves the interactive local UI for the selected project until interrupted and prints the link to open (`url` with `--json`; keep the part after `#`, which signs the tab in) (see [ui.md](ui.md)).

## doppellint

`go run ./tools/doppellint [--json] [dir]`. Runs static invariant checks (`0` clean, `1` findings, `2` error; with `--json`, prints `{"ok":bool,"findings":[...],"error":{...}}`).
