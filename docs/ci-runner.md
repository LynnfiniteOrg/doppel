# CI runners

Jobs use standard GitHub-hosted runners. Builds and tests have read-only repository permissions.
Workflows use the pull request event for proposed changes. Do not run contributor code
with deployment credentials or on personal machines.

Require only `pr-check` on `main`. [CI](../.github/workflows/ci.yml) runs on
every PR and [selects jobs](../scripts/ci_paths.py) from the merge diff.
Documentation-only changes still get a verdict. A failed plan, failed or
cancelled test, or unexpected skip blocks the check. The platform workflows
also support manual runs. Keep the check name in sync with the
[branch ruleset](../scripts/prepare-rulesets.py).

- [Linux](../.github/workflows/ci.yml) runs the offline suite with Postgres on code changes. Set `all_backends` on a manual run to exercise both backends. Both Linux offline suites use Ubuntu 24.04. Before upgrading the image, check that the Python socket test can rebind a listener held in a reference cycle.
- [macOS](../.github/workflows/macos.yml) tests platform-specific packages and the native preload shim on relevant changes.
- [Windows](../.github/workflows/windows.yml) tests process cleanup, locking, the Win32 shim and Postgres signalling on relevant changes.
- [Install smoke](../.github/workflows/install-smoke.yml) tests installer changes on Linux, macOS and Windows for same-repository PRs into `main` only. A maintainer can run it manually on `main`.
- [Nightly](../.github/workflows/nightly.yml) runs every day at 04:00 UTC or by manual dispatch. It tests both state backends, cross-compilation, Python scripts, public apps, Docker, Node 22.6, XFS reflinks and the full macOS suite.
- [Packaging](../.github/workflows/release.yml) builds Linux and macOS archives for amd64 and arm64 and a Windows amd64 ZIP. It checks the contents, checksums, native CLI, [pinned Go installs](install.md) and a local Linux image. Manual runs only produce development artifacts. The separate [beta publishing job](release.md) requires a protected tag.

## Linux PR jobs

The `test-linux` matrix has 17 jobs. The single `pr-check` waits for every
selected job. See the [Linux PR timing comparison](linux-pr-timings.md) for
the measured wait, total runner use and how to compare other runs.

- Jobs 0–2 split the output of `go list ./...` except the exact `./e2e`
  package. Job 0 also runs the Python tests.
- Jobs 3–16 use `go test -list` to discover the top-level e2e tests. Listing
  skips the CLI build. Each job builds the CLI for execution and checks the
  completed tests against its assignment. Subtests stay with their parent.

The [test runner](../scripts/ci_go_test.py) assigns expensive packages and
tests first, each to the shard with the least estimated work in its group.
New names get weight one. If a shard consistently finishes late, compare
several runs before updating the weights. Use package times or top-level
test times and account for tests that run serially.

On a Linux checkout with the CI prerequisites installed, use
`DOPPEL_REQUIRE_POSTGRES=1 python3 scripts/ci_go_test.py 4 17 > results.jsonl`
to reproduce the second e2e shard. CI also disables outbound networking before
discovery and execution. Keep the package jobs first and their count in sync
with `PACKAGE_JOBS` if you resize the matrix.

### Verify coverage across Linux shards

On Linux with Go, Node 22, Ruby with WEBrick and PostgreSQL installed, run
these commands from the repository root.

```sh
go mod download
(cd examples/booking && npm ci --no-audit --no-fund)
python3 scripts/ci_verify_shards.py
```

The verifier lists tests with Go, then runs each Linux PR shard in matrix
order. It requires PostgreSQL and sets `GOPROXY=off`. It does not isolate
the network. Each job writes a separate JSON log in the temporary directory
printed at startup. Keep those logs local.

Each (package, top-level test name) pair must finish exactly once across
the logs. A Go `skip` counts as a completion, so an intentional skip differs
from a test missing from all shards. Subtests must appear on the same shard
as their parent. A failed job makes the command fail even if coverage matches.

The full check runs on demand. The first package job already runs the
lightweight regression cases, including a deliberately duplicated assignment.
Run them separately with `python3 -m unittest discover -s scripts`.

## Nightly jobs

The scheduled and manual runs use the same matrices. Each full suite starts
with one job for the Python tests and non-e2e Go packages. The other jobs
use the same test discovery and completion checks as PRs.

- Linux runs seven e2e shards with both backends in a loopback-only network
  namespace. To reproduce the first shard locally after installing dependencies,
  run `DOPPEL_REQUIRE_POSTGRES=1 DOPPEL_ALL_BACKENDS=1 python3 scripts/ci_go_test.py 1 8 --package-jobs 1 --timeout 40m > results.jsonl`.
  The local command does not isolate the network.
- macOS runs three e2e shards with the default backend selection.
- Windows and Darwin cross-compilation run on separate Ubuntu hosts.
  Public apps, Docker, Node 22.6 and XFS each run independently. The public
  and Docker jobs have separate caches because only Docker runs PocketBase.

Matrix jobs keep running when a sibling fails. To compare nightly performance,
measure the elapsed time of the whole workflow and sum job times separately
to account for repeated setup and runner availability.

## Local-only checks

Checks that have not caught regressions in CI are run locally when touching relevant code instead of on every PR:

- Cross-OS `doppellint`, `go vet`, and test compilation (`linux/amd64`, `darwin/arm64`, `windows/amd64`): `python scripts/check-local.py`
- Full SQLite + Postgres sweep for backend-agnostic e2e tests: `DOPPEL_ALL_BACKENDS=1 go test ./e2e/... -count=1`
- Container runtime tests: `DOPPEL_CONTAINER_IMAGE=doppel-runtime:local DOPPEL_REQUIRE_CONTAINER=1 go test ./e2e -count=1 -run 'NativeTCPIsolation|SideEffectingReadiness|ContainerPostgres|ContainerHTTPCapture|ContainerExpectedChanges|PublicPocketBase'`
- Public app integration tests: `DOPPEL_PUBLIC_APPS=1 go test ./e2e/ -count=1 -run Public`
