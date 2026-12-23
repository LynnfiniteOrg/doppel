# Compatibility and known limits

Start with a trusted HTTP app, a repeatable way to seed test data, and one user flow you can script. The easiest first check uses SQLite and a Node.js or Python app that reads its listening port from the environment. The [booking example](../examples/booking/) uses Node.js 22.6 or newer and npm. Building the CLI from source requires Go 1.26.5 or newer.

## Choose a runtime

| Host | App listener | Native clock and randomness | TCP-only apps |
| --- | --- | --- | --- |
| Linux (amd64, arm64) | Node.js, Python and supported Ruby listeners can use a private Unix socket. | The kernel shim needs permission to trace child processes. The native preload needs a C compiler. | Local Linux Docker daemon over a Unix socket. |
| macOS (arm64, amd64) | Same Unix socket routing as Linux. | Native preload needs a C compiler. System Integrity Protection and hardened apps can prevent injection. | Local Linux Docker daemon over a Unix socket, such as Colima. |
| Windows (amd64) | Node.js and Python can use named pipes. Automatic Ruby routing is unavailable. | Opt in with the [MSVC test header](config.md#native-windows-test-builds). It affects only code built with that header. | Native Docker named pipes are unsupported. Run the CLI and app on a supported Linux or macOS host. |

The table describes runtime capabilities. A cross-compiled archive alone does not establish that an app works on that architecture.

Set the port your server reads to `${DOPPEL_PORT}` in `app.env`. For example, the [booking config](../examples/booking/doppel.json) sets `PORT`. If the server bypasses the runtime hooks, bind `DOPPEL_APP_SOCKET` explicitly or use the [isolated runtime](runtime.md). A server that only opens a host TCP port can fail with `app_requires_isolation`. Scenarios should append paths to `DOPPEL_APP_URL` so they preserve its private prefix.

## Connect the state you want to compare

| State | How to connect it | What to check |
| --- | --- | --- |
| SQLite | Set the app's database filename to `${DOPPEL_SQLITE_PATH}`. For a URL-based setting, check the driver's URL syntax. | A hard-coded path can point both runs at the same database. Confirm that the expected table is observed. |
| PostgreSQL | Use `${DOPPEL_DATABASE_URL}` or the [individual connection variables](config.md#variables-doppel-provides). Install local server tools including `initdb` and `pg_ctl`. Set `DOPPEL_PG_BIN` to their directory if needed. | Use disposable data. Each fork gets a local instance. A running shared database is unnecessary. |
| Files | Write artifacts under `${DOPPEL_FILES_DIR}`. | Writes elsewhere, including in the checkout, can persist outside the fork. |
| External services | Configure a [service fake](config.md#fakes) and point the SDK at it. For other HTTP services, configure [record/replay](fakes/http.md). | Verify the expected calls appear. A fake implements a subset of its provider's behavior. |

SQLite and PostgreSQL are the two database adapters. Other databases, queues and caches do not automatically get a private copy. If the filesystem lacks copy-on-write support, doppel copies files, which can increase disk use for large snapshots.

## Framework setup

`doppel init --dry-run --json` inspects project files. Read `config`, `warnings` and `manual_steps` before accepting the draft. The following examples cover specific app layouts.

- **Django** — Check the selected settings module, database variable and allowed hosts. A reusable package may need a runnable test site. See [Django setup](cli.md#django-projects).
- **Rails** — Check the SQLite URL and listener configuration. The [Store walkthrough](../examples/public/onboarding/) uses Puma with an explicit Unix socket.
- **Next.js** — Build both checkouts before comparing production servers. The [portfolio walkthrough](../examples/public/onboarding/) uses a shared build ID to avoid unrelated HTML differences.
- **Express** — The [RealWorld example](../examples/public/realworld/) uses Prisma and PostgreSQL. Use Node.js 22 for that pinned application. A dependency fails on Node.js 26.
- **FastAPI and other Python servers** — Verify the server command, listener and health route. Python's `-I` and `-S` options can bypass the shim. doppel sets the clock on Python's own `date` and `datetime` classes, tested on CPython 3.9 to 3.15 and PyPy 3.11. A Python that refuses this, such as GraalPy, stops at startup with `doppel cannot control ...` instead of using the real clock. An API may legitimately return 404 at `/`, so choose a route with a known response.

## When a clean diff can mislead

1. **Check both runs.** Run `doppel check --code . --json` twice before editing. A scenario that fails on both sides exits 2, but one that ignores bad responses still exits 0. Read `warnings` and check the actual HTTP statuses in `coverage.endpoints`. For multiple scenarios, inspect each entry in `scenarios`. A readiness probe accepts responses below 500, including 401 and 404.
2. **Check coverage.** A snapshot saves state, not source code. Keep an unchanged checkout for comparison. Try one deliberate change on a disposable copy and check that the expected response, row, file or call appears in the diff. HTTP comparisons alone cannot verify browser layout, client-side interactions or accessibility.
3. **Check noise.** `--control=auto` reruns the original on a difference. It cannot identify noise unique to the candidate. Times saved by [overlapping requests](cli.md#requests-that-overlap), concurrent draws from the same random stream, uninstrumented processes and remote services can vary. Review [determinism limits](config.md#determinism) before accepting differences with `--expect`.
4. **Check times.** Rows saved by one request, or by a seed command between requests, share a timestamp, so code that picks the newest of them may pick the same row on both sides. See [what still shares a time](config.md#a-clock-that-steps). With `"clock_step": "0s"` this applies to every row. Setting `clock_step` also turns off the [runs that test requests in the same second](config.md#requests-in-the-same-second). A long scenario can also outlive a login, because each request moves the clock.

Use synthetic data and test credentials. The host proxy relies on [cooperating clients](config.md#what-routing-cant-reach). Clients that ignore it can reach real services. `snapshot --record` deliberately contacts configured origins. The isolated runtime restricts networking but mounts project and store paths writable. Inspect recordings and reports for sensitive values before sharing them.
