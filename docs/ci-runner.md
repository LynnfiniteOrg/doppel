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

The `test-linux` matrix runs six jobs in parallel. Job zero runs the Python
script tests and every Go package except `./e2e`. Each other job discovers
the runnable e2e tests with Go and takes every fifth name, starting at its
own offset. This keeps subtests together and picks up new tests automatically.
The [test runner](../scripts/ci_go_test.py) checks each shard's top-level
results against its assignment. The single `pr-check` waits for the entire
matrix. The nightly suite still runs all packages together.

On a Linux checkout with the CI prerequisites installed, use
`python3 scripts/ci_go_test.py 2 6 > results.jsonl` to reproduce the second
e2e shard. CI also disables outbound networking before discovery and execution.
Keep the packages job first if you resize the matrix.

## Local-only checks

Checks that have not caught regressions in CI are run locally when touching relevant code instead of on every PR:

- Cross-OS `doppellint`, `go vet`, and test compilation (`linux/amd64`, `darwin/arm64`, `windows/amd64`): `python scripts/check-local.py`
- Full SQLite + Postgres sweep for backend-agnostic e2e tests: `DOPPEL_ALL_BACKENDS=1 go test ./e2e/... -count=1`
- Container runtime tests: `DOPPEL_CONTAINER_IMAGE=doppel-runtime:local DOPPEL_REQUIRE_CONTAINER=1 go test ./e2e -count=1 -run 'NativeTCPIsolation|SideEffectingReadiness|ContainerPostgres|ContainerHTTPCapture|ContainerExpectedChanges|PublicPocketBase'`
- Public app integration tests: `DOPPEL_PUBLIC_APPS=1 go test ./e2e/ -count=1 -run Public`
