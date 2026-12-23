# doppel

## Your tests passed. What changed?

**doppel is a local regression checker for coding agents.** It runs the same scenario on your original code and the agent’s branch, starting each from the same data. The agent gets a ranked diff of HTTP responses, database writes, files, outbound calls, emails and SMS.

Take a [booking cancellation](examples/booking/). Before and after a refactor, the endpoint returns `200 OK`, the database says `cancelled`, and the scenario passes. **Only the original asks Stripe for a refund.** Here’s what doppel reports.

```text
summary
  1. [high] missing stripe request: POST /v1/refunds
  2. [high] missing stripe webhook: POST /webhooks/stripe (charge.refunded)
  3. [high] missing email: "Refund issued" to sam.rivera@example.com
```

The [scenario](examples/booking/scenario.ts) never asserted that a refund should happen. Your agent can see the missing call, restore it and rerun the comparison before you review the code.

[Try the demo](#catch-the-missing-refund) · [How it works](#how-it-works) · [Give your agent a task](#give-your-agent-a-task) · [Use your own app](#use-your-own-app) · [Compatibility and limits](docs/compatibility.md)

## Install

To run the demo, build from source with Git and Go 1.26.5 or newer. For the standalone CLI, see the [install guide](docs/install.md).

```sh
git clone https://github.com/LynnfiniteOrg/doppel.git
cd doppel
go build -o bin/ ./cmd/doppel
./bin/doppel version --json
```

The source build reports `dev`. On Windows the executable is `bin/doppel.exe`. To use `doppel` in other projects, add this checkout’s `bin` directory to your `PATH`.

## Catch the missing refund

Start in the repository root after [building doppel](#install). You’ll need Node.js 22.6+ and npm. The demo uses SQLite, synthetic bookings and local substitutes for Stripe, email, SMS and S3. No Docker, accounts or API keys required.

**1. Check the original against itself.** The scenario signs up a customer, books a slot, pays and cancels. Look for `same behavior` and two successful scenario runs.

```sh
cd examples/booking
npm ci
../../bin/doppel check --code .
```

**2. Introduce the regression.** This [helper](examples/booking/make-refund-demo.mjs) copies the app into `.doppel-no-refund` and removes one call from the copy. It leaves the original untouched and refuses to overwrite an existing copy.

```sh
node make-refund-demo.mjs
../../bin/doppel check --code .doppel-no-refund --control=auto
```

**Exit code `1` is expected here.** Check that the base, branch and [control](#what-can-still-vary) runs all passed. The missing request, webhook and email explain why doppel reports `CHANGED behavior` even though both cancellations succeeded.

## Give your agent a task

**3. Ask your agent to fix the copy.** Give it this prompt from the repository root.

> From `examples/booking`, run `../../bin/doppel check --code .doppel-no-refund --control=auto --json`. This refactor should preserve behavior. Explain the differences, fix only `.doppel-no-refund/src/server.ts`, and rerun the same command. Confirm both runs passed, the cancellation endpoint returned 200 and the diff is empty. Tell me what the scenario didn’t cover.

<details>
<summary>Try the fix yourself</summary>

In `examples/booking/.doppel-no-refund/src/server.ts`, replace `// Refund omitted for the demo.` with the line from the [original cancellation handler](examples/booking/src/server.ts).

```ts
await stripe.refunds.create({ payment_intent: String(booking.payment_intent_id) });
```

From `examples/booking`, rerun the comparison.

```sh
../../bin/doppel check --code .doppel-no-refund --control=auto
```

Expect `same behavior`, two successful runs and exit code `0`. To repeat the demo later, rename the copy before running the helper again.

</details>

## How it works

On the first `doppel check`, doppel seeds the database and files and saves a snapshot. Each check starts the original and changed apps on separate writable copies of that snapshot, called forks. It runs the same scenario against each app and compares what happened. Later checks can reuse the starting data. They still run both versions of the code.

In the booking demo, the app requests a refund through the Stripe SDK. A [local Stripe fake](docs/fakes/stripe.md) records the request and sends a webhook back to the app, which triggers the confirmation email. That's why removing one line produces three differences.

### Why timestamps and IDs match

The [booking app](examples/booking/src/server.ts) calls `new Date()` and `crypto.randomUUID()` when it creates a user. Before Node.js loads the app, doppel loads a small module called a shim that intercepts those calls. This keeps timestamps and IDs repeatable while the code runs, so doppel can still flag a genuine change to either field.

**Time moves one second per request.** The app's clock starts at `2026-01-05T09:00:00Z` unless you set `clock` in [`doppel.json`](examples/booking/doppel.json). It advances one second before each seed or scenario request reaches the app, regardless of how long the test takes. Rows saved by separate requests that don't overlap get different times, so code that picks the latest of them has a clear answer. A long scenario can [reach the expiry](docs/config.md#a-clock-that-steps) of a login or code. Bugs that need two requests in the same second would hide from a moving clock, so `check` also runs both sides [with the clock standing still](docs/config.md#requests-in-the-same-second). Set `clock_step` to change the step, or to `"0s"` to keep time fixed. Setting it turns the second runs off.

| Booking scenario | With `"clock_step": "0s"` (UTC) | Default clock (UTC) |
| --- | --- | --- |
| `POST /users` | 09:00:00 | 09:00:01 |
| `GET /slots` | 09:00:00 | 09:00:02 |
| `POST /bookings` | 09:00:00 | 09:00:03 |

**Randomness has a separate control.** Both forks use the same `seed`. With the default [`"streams": "file"`](docs/config.md#a-stream-per-request), the Node.js shim gives each source file a fresh sequence for each numbered request. The user and booking get different UUIDs, but each matches its counterpart on the other fork.

An extra `randomUUID()` call during signup can shift the next ID in that file. The later booking request still gets the same booking ID.

### What can still vary

Concurrent calls sharing a sequence, remote services, and code that bypasses the shim can still produce different results. With [`--control=auto`](docs/cli.md#check), a difference triggers another run of the original code on a fresh fork. That helps identify values that vary even without a code change. It can't detect noise in events that happen only on the branch.

See [runtime support and limits](docs/config.md#determinism) for Node.js, Python, Ruby, and native apps, and [how the clock advances](docs/config.md#a-clock-that-steps) for configuration details.

## Use your own app

Start in the checkout you trust, before making the change. With `doppel` on your `PATH`, preview what it detects, then generate a starter config.

```sh
doppel init --dry-run
doppel init
```

Review [`doppel.json`](docs/config.md) and any manual setup steps. Connect the app to the SQLite or Postgres database doppel creates for each fork, seed the data your scenario needs, and script one user flow. For TCP-only apps, see the [isolated runtime](docs/runtime.md).

Run `doppel check --code . --json` twice on unchanged code. Look for exit 0, `changed: false` and no surprising `warnings`. Check [coverage](docs/compatibility.md#when-a-clean-diff-can-mislead) for the endpoints and status codes you care about. A clean diff says nothing about paths the scenario never exercised.

Keep that checkout unchanged. Give your agent a separate checkout with the same config and scripts, install dependencies in both, then compare the agent’s change.

```sh
# Run from the original checkout. The second checkout contains the change.
doppel check --code ../my-app-branch --scenario all --control=auto
```

Multiple agents can reuse the same snapshot while making independent changes to their test data. For intentional changes, [review the diff and record what you expect](docs/cli.md#expected-changes) so that unrelated changes still stand out.

| Exit | What to do |
| --- | --- |
| `0` | Behavior matched or satisfied your expectations. Two failures can match. Check that both scenarios succeeded and exercised the intended paths. |
| `1` | Review the differences, scenario failures or unmet expectations. |
| `2` | Fix the setup or execution error before relying on the result. |

Use `--json` for [coding agents](docs/agents.md) or `--format markdown` for a pull request. See the [Claude Code integration](integrations/claude-code/) and [Rails, Django, and Next.js walkthroughs](examples/public/onboarding/).

**Use test credentials and trusted code.** Snapshots and diffs stay local. Host apps can still make network requests, and HTTP recording contacts configured services. Review the [network limits](docs/config.md#outbound-calls) and [isolated runtime](docs/runtime.md).

## Local UI & dashboard

- `doppel ui` (`http://127.0.0.1:7846`): interactive browser UI for scenarios, diff/check inspection, expectations, and config editing ([docs/ui.md](docs/ui.md)).
- `doppel dashboard` (`http://127.0.0.1:7845`): read-only history & run-trend viewer ([docs/dashboard.md](docs/dashboard.md)).

## Layout

- `cmd/doppel/`, `internal/`: Go CLI, engine, diff, state backends (SQLite, Postgres), determinism shims, and 22 third-party service fakes ([docs/fakes/s3.md](docs/fakes/s3.md), etc.).
- `examples/booking/`: TypeScript demo app; `examples/python-orders/`: pure-stdlib Python 3 demo app; `examples/public/`: PocketBase, RealWorld, Ghost configs.
- `e2e/`: end-to-end tests across backends.
- `runtime/`: Linux Docker image for TCP-only apps (`docs/runtime.md`).
- `docs/`: [CLI](docs/cli.md), [config](docs/config.md), [fakes](docs/config.md#fakes), [agents](docs/agents.md), [runtime](docs/runtime.md), [UI](docs/ui.md), [dashboard](docs/dashboard.md), [CI runners](docs/ci-runner.md).

## Running tests

- Local test UI: `go run ./tools/testui` (`http://127.0.0.1:7846`).
- Cross-OS preflight: `python scripts/check-local.py` (`doppellint`, `go vet`, and `go test -c` for `linux/amd64`, `darwin/arm64`, `windows/amd64`).
- Full suite (including `e2e/`): `go test ./... -count=1 -timeout 60m`.
- On Linux, `go test ./internal/shim -run TestKernel -count=1` checks child execs, vDSO handling and random draw ordering. See [random streams](docs/config.md#random-streams) for the limits.

## Contributing and security

See [Contributing](CONTRIBUTING.md) for bug reports, fixes and feature proposals.
Please [report security issues privately](.github/SECURITY.md).

## License

doppel is licensed under the [Apache License, Version 2.0](LICENSE).
The CLI also includes software covered by [third-party notices](THIRD_PARTY_NOTICES).
