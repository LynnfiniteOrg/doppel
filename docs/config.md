# doppel.json

`doppel.json` configures state, app boot, scenarios, fakes, and determinism. `--code dir` runs another checkout using that checkout's config.

```json
{
  "name": "booking",
  "state": { "type": "sqlite", "databases": ["booking.db"] },
  "files": { "dirs": ["uploads", "receipts"] },
  "env": { "DATABASE_PATH": "${DOPPEL_SQLITE_PATH}", "UPLOAD_DIR": "${DOPPEL_FILES_DIR}/uploads" },
  "snapshot": { "setup": [["node", "migrate.js"]], "seed": [["node", "seed.js"]] },
  "run": { "setup": [["node", "migrate.js"]] },
  "app": {
    "command": ["node", "server.js"],
    "env": { "PORT": "${DOPPEL_PORT}" },
    "ready": { "path": "/health", "timeout": "30s" }
  },
  "scenarios": {
    "default": { "command": ["node", "scenario.js"], "env": { "APP_URL": "${DOPPEL_APP_URL}" } }
  },
  "fakes": {
    "stripe": { "webhook_path": "/webhooks/stripe" },
    "mail": { "provider": "resend" },
    "sms": { "provider": "twilio" },
    "s3": { "buckets": ["invoices"] }
  },
  "clock": "2026-01-05T09:00:00Z",
  "seed": "doppel"
}
```

Top-level optional knobs: `limits.max_concurrent_runs` (`0..256`, overrides `DOPPEL_MAX_CONCURRENT_RUNS` / `--max-concurrent-runs`, excluded from snapshot fingerprint) and `pool.size` (`0..64`, pre-warmed forks per snapshot, overrides `DOPPEL_POOL_SIZE` / `pool warm --size`, excluded from snapshot fingerprint).

Commands are argv lists run in the config directory. Doppel expands `${VAR}` in top-level `env`
against the process environment and generated variables. The server adds `app.env` and each
scenario adds its own `scenarios.<name>.env` independently. Command arguments see the resulting
environment. Keys within the same map cannot reference each other. Unknown `DOPPEL_*` references
in these fields are checked before startup. This check covers names only. Availability depends
on the backend, phase and enabled fakes. Run `doppel help config` for an example.

Key defaults: `state.databases: ["app.db"]`, `state.database: "app"`, `app.ready: {"path":"/","timeout":"60s"}` (or `tcp: true` or `log: "MARKER"` — set one), `app.idle: {"wait":true,"timeout":"2s"}`, `scenarios.<name>.timeout: "5m"`, `clock_step: "1s"`, `streams: "file"`.

## Snapshot inputs and staleness

Snapshots record SHA-256 fingerprints of `state`, `env`, `runtime`, `runtime.env`, `snapshot.setup`, `snapshot.seed`, `snapshot.inputs`, `app.command`, `app.env`, `app.ready`, `fakes`, `clock`, `seed`, `streams`, `clock_step` unless it is `"0s"`, and when set `files.dirs` and `app.host`. Excluded: `name`, `run.setup`, `scenarios`, and `app.idle`.

Tracked files automatically include existing files named in `snapshot.setup`/`snapshot.seed`/`app.command` arguments (or in expanded user env vars) and any standard lockfiles (`package-lock.json`, `go.sum`, `Cargo.lock`, etc.) under the project root. Add indirect assets/templates/fixtures via `snapshot.inputs` relative paths or globs (symlinks outside or inside globs are skipped). Generated `DOPPEL_*` and proxy vars stay symbolic so dynamic ports/dirs don't cause rebuilds.

## Copy data in the setup, don't link to it

`snapshot.setup` must **copy** existing data into `DOPPEL_STATE_DIR` and `DOPPEL_FILES_DIR`. A link leads every fork to the same original, so the runs would overwrite your data and each other's.

```sh
cp -R uploads "$DOPPEL_FILES_DIR/uploads"            # right
ln -s "$PWD/uploads" "$DOPPEL_FILES_DIR/uploads"     # refused: outside_link
```

Doppel stops with `outside_link` when a symbolic link leads out of its data folder, even if the app only reads what is there. It checks after `snapshot.setup`, after the seed, when it makes a fork, after `run.setup` and before a fork runs. Symbolic links that stay inside keep working, and one to a full path inside the folder is turned into a relative one. It also refuses:

- Windows junctions, also those that stay inside, because a junction can't move along with its folder
- PostgreSQL tablespaces, because forks would share their files
- folders that doppel can't list but the app may enter, because a link in there would go unseen

If a run makes a link that leads out, doppel leaves it alone and reports it.

A hard link (`ln` without `-s`) also shares a file with the original. After `snapshot.setup`, the seed and `run.setup`, and before a fork runs again, doppel gives the snapshot or fork its own copy of each file that has another name outside it. Until then a write goes to the original, so a setup command, app or scenario that links a file and writes to it in the same step still changes your data. A sparse file may take its full size once it is separated. Doppel doesn't look for hard links in PostgreSQL's own data folder.

A snapshot from an older doppel may contain such a link. Change the setup to copy the data, then run `doppel snapshot base --replace`.

## Variables doppel provides

- **App & scenario:** `DOPPEL_APP_URL` (includes a per-run secret path prefix; append paths cleanly without discarding it; [`/_doppel/wait`](#the-wait-endpoint) and [`/_doppel/inbox`](#the-live-inbox-endpoint) live under it), `DOPPEL_APP_PUBLIC_URL` (set when `app.host` is configured), `DOPPEL_APP_SOCKET` (private app socket or Windows named pipe), `DOPPEL_PORT`.
- **State & files:** `DOPPEL_STATE_DIR`, `DOPPEL_SQLITE_PATH` (first SQLite database), `DOPPEL_DATABASE_URL` (Postgres), `DOPPEL_PG_HOST`, `DOPPEL_PG_PORT`, `DOPPEL_PG_USER`, `DOPPEL_PG_DATABASE`, `DOPPEL_FILES_DIR`, `TMPDIR`/`TEMP`/`TMP`. Ephemeral Postgres uses non-durable deterministic settings including `min_wal_size=2MB`. Eligible SQLite and Postgres snapshots can store an owner-only (`0600`) `state.dump.json.gz`. See [how comparisons read saved state](cli.md#reading-saved-state).
- **Determinism & outbound:** `DOPPEL_CLOCK`, `DOPPEL_CLOCK_FILE`, `DOPPEL_CLOCK_STEP_MS`, `DOPPEL_SEED`, `DOPPEL_STREAMS`, `DOPPEL_PID`, `DOPPEL_CONTROL`, `DOPPEL_CONTROL_DIR`, `HTTP_PROXY`/`HTTPS_PROXY`/`NO_PROXY`, `DOPPEL_OUTBOUND_PROXY`, `DOPPEL_OUTBOUND_ROUTES`, `DOPPEL_OUTBOUND_APP_HOST`, `NODE_OPTIONS`, `PYTHONPATH`, `PYTHONHASHSEED`, `RUBYLIB`, `RUBYOPT`, plus per-fake `DOPPEL_FAKE_<NAME>_*` vars and TLS trust vars (`NODE_EXTRA_CA_CERTS`, `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE`, `AWS_CA_BUNDLE`, `DENO_CERT`).
- **User-set knobs (not generated):** `DOPPEL_PG_BIN`, `DOPPEL_PG_TEMPLATE_CACHE`, `DOPPEL_PG_SLOTS`, `DOPPEL_CLONE` (`copy` forces file copy over CoW), `DOPPEL_MAX_CONCURRENT_RUNS` (`0..256`), `DOPPEL_POOL_SIZE` (`0..64`), `DOPPEL_SQLITE_WRITEBACK` (`1` adds [preallocation and immediate writeback on Linux](performance.md#storage-and-interpretation), `0` copies large SQLite forks in the ordinary way without a writeback hint), `DOPPEL_NODE_COMPILE_CACHE` (`0` turns off doppel's [Node compile cache](#the-node-compile-cache)), `DOPPEL_EPHEMERAL_DIR` (off by default; an absolute path to a RAM-backed directory such as `/dev/shm` where `check` keeps the SQLite forks it discards, on Linux only; see [RAM-backed check forks](performance.md#ram-backed-check-forks)).

## The app's stable address

Set `"app":{"host":"app.doppel.test"}` when the app checks `Host`, embeds its origin in links/cookies/OAuth redirects, or calls itself. `doppel` translates `http://app.doppel.test` between the app and scenarios (`Host` header + `Location` rewrites; JSON/HTML body links are not rewritten). Hostname must be a valid DNS name (not IP, `localhost`, or `doppel-fake-*`).

## Files

Apps writing local artifacts should use `DOPPEL_FILES_DIR` (pre-created subdirectories via `files.dirs`). Store relative paths in DB records rather than `DOPPEL_FILES_DIR` itself so forks produce empty diffs. Files are CoW-cloned on fork and diffed by hash + unified text diff ([diff](cli.md#diff)).

## Temporary files

Each run gets an isolated `TMPDIR`/`TEMP`/`TMP` directory inside the run dir; occurrences of that path in recorded JSON/headers normalize to `${TMPDIR}`. Do not persist `TMPDIR` paths into the database or app state across runs.

## Compressed bodies

`gzip` and `deflate` HTTP bodies up to 64 MiB are decompressed for diffing and noise learning (strips `Accept-Encoding` encodings beyond `gzip`/`deflate`). Larger or invalid payloads fall back to base64 + SHA-256 with a warning.

## Migrations on a branch

Use `run.setup` when branches may change database schema. Commands must be idempotent, run from `--code` against the fork's database, and are compared relative to the snapshot baseline under `setup` in every diff.

By default, a setup command has exclusive use of its checkout during a check. If every command writes only to its own fork and can run alongside other setups and apps in that checkout, set `run.setup_isolated` to `true`. This lets the base and branch start concurrently even when they use the same directory. Every fork still runs all its commands in order and records the post-setup baseline before starting its app. Keep the default for commands that install packages, generate code or update shared files.

```json
{ "run": { "setup": [["node", "migrate.js"]], "setup_isolated": true } }
```

## Determinism

**Ordering & shims:** `doppel` removes randomness at its source rather than via ignore rules:
- **Node.js (macOS, Linux, Windows):** `NODE_OPTIONS` preload fixes `Date`, `crypto.random*`, `Math.random`, `process.pid`, HTTP server binding to `DOPPEL_APP_SOCKET`, outbound routing/TLS trust, deterministic offline `dns.lookup` synthesis (see [Outbound calls](#outbound-calls)), and idle reporting.
- **Python (macOS, Linux, Windows):** `PYTHONPATH` (`sitecustomize.py`, chaining any pre-existing `sitecustomize`) and derived `PYTHONHASHSEED` fix wall-clock calls (`DOPPEL_CLOCK` / `DOPPEL_CLOCK_FILE`), seed `random`, `os.urandom`, `secrets`, and `uuid.uuid4` with per-program (`subprocess`), per-request (`http.server`), and per-file streams, fix `os.getpid()`, redirect listeners on `DOPPEL_PORT` to `DOPPEL_APP_SOCKET`, and handle outbound routing/blocking (limits: `-I`/`-S` flags skip `sitecustomize`, no `DOPPEL_CONTROL` idle tracking).
- **Ruby (macOS, Linux, Windows):** `RUBYLIB` + `RUBYOPT=-rdoppel_shim` fixes wall-clock calls (`Time.now`, `Time.new`, `Date.today`, `DateTime.now`, and realtime `Process.clock_gettime` via `DOPPEL_CLOCK` / `DOPPEL_CLOCK_FILE`, leaving monotonic clocks untouched), seeds `Random`, `Kernel#rand`/`srand`, `Array#sample`/`shuffle`, `SecureRandom`, and `OpenSSL::Random` with per-file streams (`DOPPEL_STREAMS`) and derived `fork`/`spawn`/`system`/`IO.popen` child streams, and works even on SIP-protected macOS `/usr/bin/ruby`. On macOS and Linux, [private socket routing](runtime.md) and [HTTP idle tracking](#waiting-for-the-app) are automatic. WEBrick and Puma handlers use the numbered request's random stream unless `streams` is `process`. The shim removes the internal `Doppel-Request` header before dispatch. `--disable-rubyopt` skips the preload.
- **Native macOS (DYLD preload) & Linux (ptrace/seccomp kernel shim):** intercepts wall-clock calls (`clock_gettime`, `gettimeofday`, `time`, `timespec_get`) and random bytes (`arc4random*`/`getentropy` on macOS, `getrandom`/`AT_RANDOM` on Linux including wrapper-started static binaries, and `/dev/urandom`/`/dev/random` across `open`/`openat`/`fopen`/`freopen`, `dup`/`dup2`/`dup3`, inherited descriptors `0..63`, `read`/`pread`/`readv`, and stdio `fread`/`fgetc`/`getc`/`getchar`/`fgets`/`ungetc` plus Linux large-file/unlocked/fortified variants).
- **Native Windows:** [Opt in at compile time](#native-windows-test-builds) for Win32 wall clocks, GUIDs and system-preferred random bytes in MSVC C/C++ apps.
- **Out of reach (use `--control` as fallback):** static binaries that read `/dev/urandom` via raw syscalls (or static binaries on macOS), macOS SIP-protected and hardened-runtime binaries (for DYLD preload; language shims still load), concurrent draws from the [same stream](#random-streams), remote servers, uninstrumented Windows native code, macOS native preload keeping one stream per process, un-intercepted IPC/network noise, and apps that disable `app.idle` or use out-of-band sockets.
- **Stable vs port addresses:** Fakes with `ServeStable` (`fcm`, `gcal`, `github`, `mailgun`, `oidc`, `paddle`, `paypal`, `slack`, `webhooks`, `webpush`) expose `http://doppel-fake-<name>` and serve both HTTP/80 and HTTPS/443. Other fakes (`anthropic`, `captcha`, `http`, `mail`, `openai`, `postmark`, `s3`, `sendgrid`, `ses`, `sms`, `stripe`, `upstash`) expose ephemeral `127.0.0.1:<port>` URLs.

### Native Windows test builds

From an MSVC developer prompt, add `"/FI${DOPPEL_WINDOWS_SHIM}"` to the compiler arguments for your **test build only**. On Windows doppel supplies this header under the store's `shims` directory. See the [receipt service](../e2e/testdata/windows-receipts/doppel.json) for a complete example. It builds into each fork's private temp directory during both `snapshot.setup` and `run.setup`, then serves HTTP over the named pipe in `DOPPEL_APP_SOCKET`. TCP-only listeners still fail isolation checks.

- Direct calls to `GetSystemTime`, `GetLocalTime`, `GetSystemTimeAsFileTime` and `GetSystemTimePreciseAsFileTime` follow the configured clock (1601 onward) and `clock_step`. Local time uses the host time zone. Tick counts, performance counters and timers continue normally.
- `CoCreateGuid` and `BCryptGenRandom(NULL, buffer, length, BCRYPT_USE_SYSTEM_PREFERRED_RNG)` share one stream per compiled module derived from the app's role and seed. **These values are predictable. Never use them for real secrets.** Draw order matters even with `streams: "file"` or `"request"`. Children inheriting the app environment and built with the header restart the same stream.
- Only the launched app receives activation settings. The same executable started normally calls Windows directly. The header uses macros, so prebuilt code, APIs resolved dynamically, CRT calls such as `time()`, other RNG providers and runtimes such as Go and .NET remain outside its coverage. It adds no listener redirect or idle tracking.

### Starting an app alongside PostgreSQL

An app that connects lazily or retries startup connections can set
`"start_with_state": true` inside `app`. On a fresh check with a verified
snapshot, doppel starts the app while the fork's PostgreSQL server is
starting. The scenario proxy waits for both readiness checks. The reported
`state_ms` and `app_start_ms` can overlap.

This option requires PostgreSQL and an empty `run.setup`. Leave it off if
the app assumes its first database connection will succeed. If doppel needs
to read the initial tables from a running database, it waits for that read
before starting the app.

### Starting a scenario with the app

By default a scenario starts after the app is ready. For a command whose first interaction is an HTTP request to `DOPPEL_APP_URL`, set `"start_early": true` inside that scenario. The command can load dependencies while the app boots. Doppel queues connections and serves them only after readiness and isolation checks pass. Both processes still start after setup. If readiness fails, Doppel stops the scenario.

Use this only when the command can safely start before readiness. Its timeout and its own request timeouts include startup. Scripts that inspect files, query state or contact fakes before their first app request should keep the default. The timing breakdown counts the overlapping interval once, in `app_start_ms`. The remaining time goes in `scenario_ms`.

### A scenario that should fail

A scenario passes when its command exits 0. If yours is meant to exit with another code, say which one:

```json
"scenarios": {
  "rejects-bad-import": { "command": ["node", "scenarios/bad-import.mjs"], "exit_code": 3 }
}
```

The run then passes only on that code, and exiting 0 counts as a failure. Without it, a scenario that exits non-zero on both sides makes `check` [exit 2](cli.md#check). A scenario that tests a `404` or `403` and exits 0 doesn't need this. Only a `command` can set it, because a `replay` already lists the status it expects from each step.

### The Node compile cache

On Node.js 22.10 or newer, the Node processes doppel starts share a compile cache in `<store>/shims/node-cache`. These include setup, seed, the app, scenarios, and the programs and worker threads they start. Node stores the compiled code for each CommonJS, ES and TypeScript module there. Later processes and fresh forks reuse it instead of parsing and compiling the same code again.

Before Node reuses an entry, it checks that the entry was written for the same absolute path (an ES module's URL), by the same Node version and architecture with the same V8 flags, and that the module's source still has the same length in bytes and the same CRC32 checksum. If any of these differ, Node compiles the module from source and replaces the entry. A change confined to four consecutive bytes always changes the checksum. A base and a branch checkout never run each other's code, and the cache does not change what an app does or what doppel records. Damaged entries are ignored and written again. If the directory is read-only, modules are compiled as usual.

Node writes new entries when a process exits. An app that doppel stops with a signal never reaches that point. At the end of a snapshot, and of the first run in a check for each checkout and scenario, doppel asks each app thread on the [idle](#waiting-for-the-app) connection to write its entries before it stops the app, and waits up to one second. When base and branch run the same checkout, only one of them writes. This also writes an app's own cache, for example one set with `NODE_COMPILE_CACHE` in `app.env`. Signal handling and exit status are unchanged.

doppel does not enable its cache in these cases:

- `DOPPEL_NODE_COMPILE_CACHE=0` or `NODE_DISABLE_COMPILE_CACHE=1` is set. With `DOPPEL_NODE_COMPILE_CACHE=0`, doppel also doesn't ask the app to write entries.
- The process already has a cache from `NODE_COMPILE_CACHE`, or from a `NODE_OPTIONS` preload that runs before doppel's and calls `module.enableCompileCache()`.
- A `-r` or `--require` preload on the command line calls `module.enableCompileCache()` before it loads a file that isn't built into Node. doppel waits to enable its cache until these preloads finish, one of them loads such a file, or the main CommonJS module loads. After that, a call to `module.enableCompileCache()` in the app, or in an `--import` preload, returns `ALREADY_ENABLED` with doppel's directory.
- V8 collects coverage through `NODE_V8_COVERAGE` or `--experimental-test-coverage`. Functions loaded from a cache would make it less precise.

The first check after the cache is emptied, or after many modules change, compiles them and writes their entries. This makes that check slower than one without the cache. Set `DOPPEL_NODE_COMPILE_CACHE=0` if checks rarely reuse entries, for example a one-off CI check of a checkout at a new path in a new store. Also set it if the store is on a slow or network file system, or to rule the cache out while troubleshooting. A snapshot writes the entries for the code it runs. The directory is readable only by its owner. At most once an hour, doppel removes temporary files left behind for over an hour by writers that were stopped. If entries exceed 512 MiB, it removes the oldest until half that size remains. You can delete the directory at any time. For example, the Booking cache uses about 1.4 MiB and the Ghost cache about 28 MiB. See [the measurements](performance.md#node-compile-cache).

### Waiting for the app

Node apps automatically track active timers (`< 2s`), async work, and child processes via `app.idle` (default `wait: true`, `timeout: "2s"`). Before delivering the next scenario request or finishing the run, `doppel` waits until both fakes (and webhook queue) and the app are idle. Disable via `"app":{"idle":{"wait":false}}`.

On macOS and Linux, Ruby reports WEBrick and Puma requests through `DOPPEL_CONTROL` until the server finishes writing the response, including streamed bodies. It also counts in-flight `Net::HTTP` requests. Idle keep-alive connections, raw socket traffic, detached background jobs and hijacked connections after handoff are outside this tracking. Use [`/_doppel/wait`](#the-wait-endpoint) with an inbox or SQL predicate to wait for an observable background effect.

#### The live inbox endpoint

`GET ${DOPPEL_APP_URL}/_doppel/inbox` lets a seed command or scenario read messages and outbound
webhooks captured during the current snapshot build or run without polling the app or peeking at
database tables. doppel's proxy answers it after settling in-flight work (when no other scenario
request is in flight): it never reaches the app, takes no `Doppel-Request` number, does not advance
`clock_step`, and is never recorded in `calls.jsonl` or diffs. Any other HTTP method gets `405`
(`Allow: GET`).

It captures successful (`2xx` / SMTP `250`) deliveries during the current build or run across
the unnormalized recorded event payloads (so URLs generated from `DOPPEL_APP_URL` retain the run's
proxy prefix and can be fetched directly; URLs generated from `app.host` keep `<app.host>` and must
still be rebased onto `DOPPEL_APP_URL`), in exact recording sequence order:

- **`email`**: emails sent via `mail` (Resend and SMTP), `mailgun` (one item per recipient on batch
  sends), `sendgrid`, `postmark` and `ses` (v1 and v2).
- **`sms`**: text messages and verification checks sent via `sms` (Twilio).
- **`webhook`**: `2xx` outgoing webhook deliveries recorded by `webhooks` (failed deliveries stay out
  of the inbox so retry waits aren't woken prematurely).
- **`slack`**: Slack incoming webhooks and Web API messages recorded by `slack`.

Filter results with query parameters (unknown parameters return `400 {"error": "..."}`):

| Parameter | Meaning |
|---|---|
| `kind` | One of `email`, `sms`, `webhook` or `slack`. |
| `service` | Exact fake service name (`mail`, `mailgun`, `sendgrid`, `postmark`, `ses`, `sms`, `webhooks`, `slack`). |
| `to` | Recipient address for `email` (`to`, `cc` or `bcc`, bare address, case-insensitive; people in `not_sent_to` don't match) or `To` for `sms`. |
| `channel` | Slack channel (leading `#` optional) or Twilio Verify channel. |
| `subject` | Case-insensitive substring of an email's `subject`. |
| `event` | Exact webhook `event`. |
| `url` | Substring of a webhook's `url`. |
| `text` | Substring across message text/HTML/subject/SMS body/Slack text/webhook payload. |
| `after` | Non-negative integer cursor returning only entries with `index > after`. |

The response is `200 {"items": [{"index": 1, "kind": "email", "service": "mail", "item": {...}}],
"total": N}`, where `total` counts all inbox entries captured so far before filtering; see
[CLI reference](cli.md#run) for exact JSON fields.

#### The wait endpoint

`${DOPPEL_APP_URL}/_doppel/wait` (any HTTP method, `?timeout=30s` max `10m`) supports three modes without reaching the app or appearing in `calls.jsonl`: (1) idle wait (no `for`), answering `200 {"idle": true}` or `504 {"idle": false, "pending": [...]}`; (2) inbox wait (`?for=inbox|email|sms|webhook|slack` + inbox filters + `&count=N`), waking on matching deliveries then settling in-flight work (`200 {"matched": true, "idle": true|false, "items": [...], "total": N}`); and (3) read-only SQL predicate wait (`?for=SELECT ...`, `?for=WITH ...`, or `?for=sql&query=...` + optional `&db=<name>` against WAL/lock-free SQLite or `READ ONLY` Postgres), matching truthy 1-col rows or non-empty multi-col results (`200 {"matched": true, "idle": true|false}`). An app's own `/_doppel/wait` or `/_doppel/inbox` path cannot be reached through the proxy.

### Random streams

Each child process and worker receives a deterministic derived stream under `seed`.

On Linux amd64 and arm64, doppel follows child execs and hides the vDSO from the program's startup auxiliary vector. This routes ordinary libc and Go `getrandom` calls through the kernel shim even on Linux 6.11+. Untraced execs, execute-only or undumpable programs, and code that locates the vDSO independently can still see real randomness.

Within each Linux process and active request, `getrandom` draws use separate streams by read length (up to 1 MiB per call), flags and worker thread name. Threads with the process name share the default stream. For example, drawing a 32-byte token no longer shifts a 16-byte ID, and neither advances the startup `AT_RANDOM` stream. This changes the bytes produced by earlier versions for the same seed.

Calls with the same length, flags and thread name still draw in arrival order. Linux thread names can be truncated or reused, and the kernel cannot identify individual goroutines. For repeatable results, use stable distinct worker names or give each logical task its own seeded generator. Go's top-level `math/rand` can vary as goroutines move between OS threads.

### A stream per request

`"streams"` controls random stream isolation (default `"file"`):
- `"file"`: distinct deterministic stream per scenario request *and* per calling source file.
- `"request"`: one stream per scenario request (slightly faster, but concurrent files can interleave draws).
- `"process"`: one stream per process/thread (sensitive to request interleaving).

### The process id

Node apps observe a stable deterministic `process.pid` (read via `process[Symbol.for("doppel.pid")]` or `process.pid`), and Python apps observe a fixed deterministic `os.getpid()` (real pid via `sys._doppel_real_pid`), avoiding PID collisions across forks in frameworks like Ghost or session generators.

### A clock that steps

The app's clock starts at `clock` (default `2026-01-05T09:00:00Z`). It moves by `clock_step` (default `"1s"`, `1ms`–`24h`) just before each seed or scenario request reaches the app and stands still between requests, however long they take. Rows saved by requests sent one after another therefore get different times, in order. Code that picks the latest of those rows then has a clear answer. Rate limits, token expiry and debounces move on too.

**Long scenarios can outlive a login.** With the default step, a 15-minute session expires after about 900 requests and a one-minute code after about 60, however short the real run is. Both sides then get the same `401`, and `check` can report the same behavior for code it never reached. `check` warns when a login (the `Authorization` header, or else the cookies) worked at least twice and was then refused with `401` on both sides, either at an endpoint that had worked or at two different ones. It stays quiet if the scenario may have ended the login on purpose, which means that just before the refusal it called a path containing `logout`, `signout` or `revoke`, or made a write this login hadn't already survived. An endpoint counts as proof that a login survived only if it later returned `401`. So the warning can miss an expiry after a write that is sent once, after writes with only new endpoints refused, when another cookie changes now and then, or when a login ends in a redirect or a `403`. Look for those in `coverage.endpoints`, and make the scenario fail on responses it doesn't expect. To fix it, give the app a longer lifetime in `app.env`, split the scenario (each one starts from the snapshot's time), or set a smaller step such as `"100ms"`, which leaves times stored in whole seconds tied.

**A window no longer than the step has always lapsed by the next request**, and a burst of requests is spread over several seconds. So with the default step alone, the scenario would never reach a hit in a one-second cache, a duplicate check or a per-second limit. `check` covers those with the runs described in [requests in the same second](#requests-in-the-same-second).

**What still shares a time**
- Rows saved by one request, one command or one background job. If the scenario depends on which of them is newest, give them explicit times in the seed script.
- A row saved when an event stream opens and the request before it, so two streams in a row can tie. This covers every `GET` whose `Accept` is exactly `text/event-stream`. Break ties by id in the app's query, or give the rows explicit times if the scenario depends on their order.
- A request and the webhooks a fake sends because of it, such as Stripe events or SMS statuses. If they moved the clock, one missing webhook would shift every later time. QStash schedules and Google Calendar changes that the scenario triggers share a time for a similar reason: they return before the app has handled them. To separate them, call [`/_doppel/wait`](#the-wait-endpoint) and then send any request to the app before the next one. Emails injected with `/_doppel/inbound` do move the clock.
- Requests that overlap. The app has one clock, so both can read the later time. A row saved partway through a stream gets the time of the latest request to arrive, so its time can vary between runs of the same code.
- Times made by code the [shims](#determinism) don't reach, such as SQLite's `unixepoch()` on Windows. These follow the real clock.
- Rows a scenario command writes straight to the database, until its next request to the app.
- Times stored in a unit coarser than the step. An app that stores whole minutes needs `"clock_step": "1m"`.

**When request counts differ**
- If one side sends an extra request, its later times are one step ahead. The extra response is a difference in its own right, and `check` adds a warning saying which side's clock moved further.
- Socket.IO long polls in an open session, their keepalives and event streams don't move the clock. How many there are, or whether one arrives before or after a request sent alongside it, varies from run to run.
- Requests sent at the same moment get their times in the order they arrive, which can vary. `check` marks a row that changed only for this reason as a [possible timing difference](cli.md#requests-that-overlap), but still exits 1. [`--control`](cli.md#control) often misses it, because it learns the noise only if the two runs of the original happen to differ. Have the scenario wait for one request before sending the next.

`"clock_step": "0s"` keeps the clock at `clock`. Rows from different requests then share one time, and a change to code that reads the newest row can go unnoticed. Set it in both checkouts. Changing it rebuilds the snapshot, and one made with `--record` must be recorded again. Use it to keep [approvals and recordings from an older version](install.md#when-upgrading-changes-results) valid, or to see a comparison without time differences.

### Requests in the same second

Some bugs show only when requests share a time: a list that lost its tie-break, a one-second cache with the wrong key, a limit that lets a burst through. A moving clock never produces them. So by default `check` runs each scenario twice on each side, in separate forks: once with the clock moving, and once with it standing still at the scenario's first step. The two run at the same time, unless you use `run.setup` or limit concurrent runs. Then the second waits for the first.

- A difference, or a different value in the same place, that only the runs with the clock standing still show is marked "only when requests share the same second", and has `"clock": "still"` in the JSON. Everything else comes from the runs where it moves.
- Before reporting one, `check` runs both sides twice more and compares every base run with every branch run. If they agree on a difference, it runs both sides another three times, so a reported one was seen in all 36 comparisons of six runs a side. It counts only if the same field, row or file differs every time, and base's own runs all have the same value in that field. In a list, base's runs must agree on that field in every item. If base's runs agree on everything at an endpoint, a different field each time also counts. Where base's runs differ only in order, such as which request in a burst is refused, the totals must differ. Otherwise the exit code stays the same, and a warning says that results varied. A bug that shows only in some runs can end as that warning.
- Code that picks between tied rows in an order doppel can't repeat, such as a Go map's, can still look changed by chance. For unchanged code that is rare: 0 of 2,400 checks here, and by simulation at most about 1 in 200.
- A value that the usual runs already changed can differ again just because the time does, as in a new token. If neither side matches a value from the usual runs, or if base's own runs differ there too, it isn't counted. The report mentions how many there were, and `still_clock.unclear` in the JSON has the number. A plain number, such as a Unix time, is read as a time only within a year of the scenario's clock. One further away can be reported twice.
- If a scenario can't get through with the clock standing still, for example because it waits for a login to expire, the report says that same-second bugs were not tested. The other runs still decide the result. A run that is still going after 10 seconds, or three times as long as the normal runs if that is longer, is stopped. A scenario that reaches its own `timeout` counts the same way. If only one side's app or setup breaks, `check` exits 2, unless the normal runs already found a difference to report.
- `still_clock` in the JSON holds these runs. Its `compared` is `false`, with a `reason`, if they couldn't be compared, or if only they made a request with [no recorded reply](fakes/http.md) and showed no difference.

**To turn this off, set `clock_step` in `doppel.json`.** `"clock_step": "1s"` keeps the default step and skips the extra runs. One checkout setting it is enough. The report then says that same-second bugs were not tested. With `"0s"` every request already shares one time.

**What it can miss.** Requests a few milliseconds apart are neither tied nor a second apart, so a bug that needs that gap can pass. An example is a limit whose window became 1 ms. To look for one, run a check with a small step such as `"5ms"` in both checkouts.

**Cost.** `check` makes four forks per scenario instead of two, eight when it looks at a difference again, or fourteen when the first three runs a side agree on one, even if the next three don't, and starts the app as many times. See [performance](performance.md#the-second-clock).

## Outbound calls

`HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`, `DOPPEL_OUTBOUND_PROXY`, and `DOPPEL_OUTBOUND_ROUTES` intercept outbound HTTP/HTTPS from cooperating runtimes, routing enabled fakes and `app.host` while blocking external internet calls (`calls.blocked` / `blocked_hosts`).

**Doppel ignores the app's own `NO_PROXY`.** Its calls to other machines are blocked and named, or go to the fake, even if the app sets `NO_PROXY` or `no_proxy`. Only calls to this computer go out directly: `localhost`, `127.0.0.1` and `::1`, so a second local service keeps working. In Node and Python, a name that your hosts file gives to this computer counts as another machine, so use `localhost` instead.

- In `env`, `app.env` and a scenario's `env`, doppel's value replaces yours for every program.
- In a start command or a `.env` file that the app loads, Node, Python and Ruby programs ignore it. Other programs, such as Go ones and `curl`, still read it there, and **their calls to the hosts it lists reach the real host without a word in the report**. So can clients in native code that a Python or Node program uses, such as `pycurl` and `grpcio`. Take `NO_PROXY` out of that command or file, or use an [isolated runtime](runtime.md), which has no way out.
- **If your app needs another machine,** such as a shared test server, its calls now fail, and `check` names the host under [blocked hosts](#blocked-hosts). No setting lets a host through. For an HTTP service, [record its answers](fakes/http.md) once with `fakes.http`, and runs replay them.

**Synthetic DNS resolution in Node:** Calls to `dns.lookup` / `dns.promises.lookup` for configured routed hostnames (exact/wildcard `doppel-fake-*`, enabled real hosts, and `app.host`) receive deterministic offline synthetic IPs (IPv4 RFC 5737 `198.51.100.*` / `203.0.113.*` / `192.0.2.*`, IPv6 RFC 3849 `2001:db8:d099::/48`) that pass private/loopback/link-local/CGNAT SSRF guards and route back through the shim on connect. Limits: strict public-unicast checks rejecting documentation ranges (e.g. `ipaddr.js`), `dns.resolve*` / UDP DNS sockets, and non-Node binaries.

### Blocked hosts

A call to a host without a fake is blocked, and `check` compares it like other calls. How much doppel sees depends on the client. For HTTPS it's usually just the host, port, number and order of the calls. For plain HTTP, many clients also show the path and body, but others, such as Node's `fetch`, show no more than for HTTPS. So a change in what your app sends can go unnoticed. The caller gets an error instead of a reply, so what follows a successful call isn't tested either.

That's why the text and Markdown output of `check` name each blocked host with its number of calls, even when both sides behave the same. The counts are totals, so they can include calls that are also listed as differences:

```text
blocked calls to hosts doppel doesn't fake: api.bank.example:443 (1 call), api.maps.example:443 (base 1 call, branch 2)
```

- At most five hosts are named per scenario. `blocked_hosts` in the JSON output has them all.
- The verdict and exit code don't change.
- To test these calls, [record the host](fakes/http.md) with `fakes.http`.

### Real host names

Enabled fakes answer transparently over HTTPS for their real provider domains:

| Fake | Real hosts |
|---|---|
| `anthropic` | `api.anthropic.com` |
| `captcha` | `challenges.cloudflare.com`, `www.google.com`, `www.recaptcha.net`, `api.hcaptcha.com`, `hcaptcha.com` |
| `fcm` | `fcm.googleapis.com`, `iid.googleapis.com`, `oauth2.googleapis.com` |
| `gcal` | `www.googleapis.com`, `calendar.googleapis.com`, `accounts.google.com`, `oauth2.googleapis.com`, `openidconnect.googleapis.com` |
| `github` | `github.com`, `api.github.com` |
| `mail` | `api.resend.com` (`provider: "resend"` only) |
| `mailgun` | `api.mailgun.net`, `api.eu.mailgun.net` |
| `openai` | `api.openai.com` |
| `paddle` | `api.paddle.com`, `sandbox-api.paddle.com` |
| `paypal` | `api-m.paypal.com`, `api-m.sandbox.paypal.com`, `api.paypal.com`, `api.sandbox.paypal.com` |
| `postmark` | `api.postmarkapp.com` |
| `s3` | `s3.amazonaws.com`, `*.s3.amazonaws.com`, `s3.*.amazonaws.com`, `*.s3.*.amazonaws.com` |
| `sendgrid` | `api.sendgrid.com` |
| `ses` | `email.*.amazonaws.com` |
| `slack` | `slack.com`, `hooks.slack.com` |
| `sms` | `api.twilio.com`, `verify.twilio.com` |
| `stripe` | `api.stripe.com`, `connect.stripe.com` |
| `upstash` | `*.upstash.io` |

Set `"real_hosts": false` inside any fake's config to disable transparent routing for that fake (`oidc`, `webhooks`, `webpush`, and `http` have no real hosts). Runs generate a store CA (`NODE_EXTRA_CA_CERTS`, `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE`, `AWS_CA_BUNDLE`, `DENO_CERT`). Setting one of these trust variables in `doppel.json`'s `env` overrides doppel's root and breaks HTTPS routing (`${VAR}` passes it through).

### What routing can't reach

- Clients that pin public keys or certificates.
- Clients ignoring proxy/trust env vars (Go on macOS/Windows, Java `cacerts`, .NET, Windows Schannel `curl.exe`, Secure Transport). Configure those clients with the fake's `DOPPEL_FAKE_*_URL` env var instead.
- Clients in native code, and programs other than Node, Python and Ruby, whose start command or loaded `.env` file sets [`NO_PROXY`](#outbound-calls).
- Ruby apps that name a proxy of their own in code, such as in `Net::HTTP.new`, or that turn the proxy off there.
- This is cooperation-based detection for local runs, not a security sandbox; use `runtime.image` for Linux network-namespace isolation.

## Inbound traffic and readiness

Host Node, Python and supported Ruby apps use a private Unix socket via `DOPPEL_APP_SOCKET`. On Windows, Node and Python use a named pipe. See [runtime isolation](runtime.md) for TCP-only apps. `app.ready` supports `path` (default `/`, must be side-effect-free HTTP `< 500`), `tcp: true`, or `log: "<marker>"`.

## Fakes

| Key | Fakes | Page |
|---|---|---|
| `fakes.anthropic` | Anthropic Messages API | [Anthropic](fakes/anthropic.md) |
| `fakes.captcha` | Turnstile, reCAPTCHA, hCaptcha | [CAPTCHA](fakes/captcha.md) |
| `fakes.fcm` | Firebase Cloud Messaging v1 & Instance ID | [FCM](fakes/fcm.md) |
| `fakes.gcal` | Google Calendar v3 & Google sign-in | [Google Calendar](fakes/gcal.md) |
| `fakes.github` | GitHub OAuth & User API | [GitHub](fakes/github.md) |
| `fakes.http.<name>` | Generic HTTP record/replay | [HTTP](fakes/http.md) |
| `fakes.mail` | Resend & SMTP | [Mail](fakes/mail.md) |
| `fakes.mailgun` | Mailgun send, events & inbound | [Mailgun](fakes/mailgun.md) |
| `fakes.oidc` | Generic OpenID Connect provider | [OIDC](fakes/oidc.md) |
| `fakes.openai` | OpenAI Chat, Responses, Embeddings, Moderations | [OpenAI](fakes/openai.md) |
| `fakes.paddle` | Paddle Billing & checkout | [Paddle](fakes/paddle.md) |
| `fakes.paypal` | PayPal REST Orders, Payments & webhooks | [PayPal](fakes/paypal.md) |
| `fakes.postmark` | Postmark send, templates & inbound | [Postmark](fakes/postmark.md) |
| `fakes.s3` | Amazon S3 object storage | [S3](fakes/s3.md) |
| `fakes.sendgrid` | SendGrid v3 Mail Send & Inbound Parse | [SendGrid](fakes/sendgrid.md) |
| `fakes.ses` | Amazon SES v1 & v2 | [SES](fakes/ses.md) |
| `fakes.slack` | Slack Web API, OAuth & incoming webhooks | [Slack](fakes/slack.md) |
| `fakes.sms` | Twilio Messages & Verify | [SMS](fakes/sms.md) |
| `fakes.stripe` | Stripe Billing, Checkout, Portal & Connect | [Stripe](fakes/stripe.md) |
| `fakes.upstash` | Upstash Redis REST & QStash | [Upstash](fakes/upstash.md) |
| `fakes.webhooks` | Outgoing webhook sink | [Webhooks](fakes/webhooks.md) |
| `fakes.webpush` | Web Push (RFC 8030) | [Web Push](fakes/webpush.md) |

All fakes share six invariants: official SDKs work offline with any credentials; unauthenticated probes are answered and logged in `stray.jsonl` rather than `calls`; unimplemented routes/params fail loudly in the provider's error shape; state persists in `fakes/` across snapshots and runs with counter IDs and `DOPPEL_CLOCK`; webhooks share a single ordered queue; and diff sections map to `calls` unless separated (`emails`, `sms`, `files`, or [declared sections](cli.md#sections-fakes-declare)).

## Replay scenarios

```json
"scenarios": {
  "checkout": { "replay": "scenarios/checkout.json", "timeout": "2m" }
}
```

Replays sequences exported with `doppel scenario --from calls.jsonl --out scenario.json` with inferred path/JSON response bindings and normalized diff comparisons. Note that non-JSON response bindings (HTML/redirects), cookies beyond inferred headers, and dynamic tokens outside inferred bindings may require a script scenario instead.

You can also write a replay file by hand. Each step sends a real request through the app proxy and checks the exact status without following redirects. This example sends one JSON request and requires a JSON response.

```json
{
  "version": 1,
  "steps": [{
    "method": "POST",
    "path": "/items",
    "json_body": { "name": "Sample" },
    "status": 201,
    "expect_json": true
  }]
}
```

Use `json_body` for a JSON value or `body` for base64-encoded bytes. A step can set only one. The default content type for `json_body` is `application/json`. Set `expect_json` when an empty or malformed response must fail the step, even if later steps never read it. Omit it for an empty response such as HTTP 204. The [PocketBase example](../examples/public/pocketbase/scenario.json) shows how to bind IDs and tokens from earlier responses.
