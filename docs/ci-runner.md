# CI runners

Jobs use standard GitHub-hosted runners. Builds and tests have read-only repository permissions.
Workflows use the pull request event for proposed changes. Do not run contributor code
with deployment credentials or on personal machines.

- [Linux](../.github/workflows/ci.yml) runs the offline suite with Postgres on code changes. Set `all_backends` on a manual run to exercise both backends. Both Linux offline suites use Ubuntu 24.04. Before upgrading the image, check that the Python socket test can rebind a listener held in a reference cycle.
- [macOS](../.github/workflows/macos.yml) tests platform-specific packages and the native preload shim on relevant changes.
- [Windows](../.github/workflows/windows.yml) tests process cleanup, locking, the Win32 shim and Postgres signalling on relevant changes.
- [Weekly](../.github/workflows/weekly.yml) runs on Mondays at 04:00 UTC or by manual dispatch. It tests both state backends, cross-compilation, Python scripts, public apps, Docker, Node 22.6, XFS reflinks and the full macOS suite.
- [Packaging](../.github/workflows/release.yml) builds Linux and macOS archives for amd64 and arm64 and a Windows amd64 ZIP. It checks the contents, checksums, native CLI, [pinned Go installs](install.md) and a local Linux image. Manual runs only produce development artifacts. The separate [beta publishing job](release.md) requires a protected tag.

## Local-only checks

Checks that have not caught regressions in CI are run locally when touching relevant code instead of on every PR:

- Cross-OS `doppellint`, `go vet`, and test compilation (`linux/amd64`, `darwin/arm64`, `windows/amd64`): `python scripts/check-local.py`
- Full SQLite + Postgres sweep for backend-agnostic e2e tests: `DOPPEL_ALL_BACKENDS=1 go test ./e2e/... -count=1`
- Container runtime tests: `DOPPEL_CONTAINER_IMAGE=doppel-runtime:local DOPPEL_REQUIRE_CONTAINER=1 go test ./e2e -count=1 -run 'NativeTCPIsolation|SideEffectingReadiness|ContainerPostgres|ContainerHTTPCapture|ContainerExpectedChanges|PublicPocketBase'`
- Public app integration tests: `DOPPEL_PUBLIC_APPS=1 go test ./e2e/ -count=1 -run Public`
