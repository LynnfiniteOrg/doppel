# doppel

Every coding agent gets its own fast, realistic copy of your app.

doppel's loop is **fork → run → diff**:

1. **Snapshot** a fully booted app once: services up, data seeded, everything warm.
2. **Fork** it per agent with copy-on-write, in seconds.
3. **Run** the same scenario against two forks, such as main and an agent's branch.
4. **Diff** what the system *did*: database writes, files, outbound calls, emails, SMS, fake-declared sections, responses, and blocked calls.

## Principles

- **Local first.** Snapshots and diffs stay on your machine. Host applications can still make network requests, and HTTP recording contacts configured services. Use test credentials and review the [network limits](docs/config.md#outbound-calls).
- **General shape, one implementation of each.** Clear interfaces for runtime, state, and fakes, built only for real targets.
- **Built for agents.** Every CLI command supports `--json` output, errors included.

## Install

Until the first tagged release, build from source. You'll need Git, access to [LynnfiniteOrg/doppel](https://github.com/LynnfiniteOrg/doppel), and Go 1.26.5 or newer.

```sh
git clone https://github.com/LynnfiniteOrg/doppel.git
cd doppel
go build -o bin/ ./cmd/doppel
./bin/doppel version --json
```

The source build reports `dev`. On Windows the executable is `bin/doppel.exe`. To run `doppel` from other projects, add the absolute path of this checkout's `bin` directory to your `PATH`.

For TCP-only apps, also [build the isolated runtime](docs/runtime.md). The [packaging workflow](.github/workflows/release.yml) checks macOS and Linux archives and a local runtime image without publishing them.

## Try it

With Node.js 22.6+ and npm, run both booking scenarios against two forks of the same checkout. This example runs without Docker.

```sh
cd examples/booking
npm ci
../../bin/doppel check --code . --scenario all
# exit 0: same behavior, 1: behavior changed or scenario failed, 2: error
```

To compare changes, replace `.` with the path to `examples/booking` in a second checkout after running `npm ci` there. Review the diff before accepting it with `--expect`. Use `--control=auto` to check for noise when differences appear.

```sh
../../bin/doppel check --code /path/to/checkout/examples/booking --scenario all --json > expected.json
../../bin/doppel check --code /path/to/checkout/examples/booking --scenario all --expect expected.json
```

See [docs/cli.md](docs/cli.md), [docs/config.md](docs/config.md), [docs/agents.md](docs/agents.md), and [integrations/claude-code](integrations/claude-code) for full usage.

For a walkthrough from `doppel init` to a verified behavior change, try the [Rails, Django, and Next.js examples](examples/public/onboarding/).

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
