# Beta packaging

A manual [package run](../.github/workflows/release.yml) is always a dry
run. It builds `dev-<12 commit characters>`, checks pinned Go installs and
the local runtime image, then stores `binaries` for three days. It cannot
publish, including when dispatched on a tag. Do not distribute these builds.

For a local rehearsal, run the following in a clean checkout on a supported
host with Go and Python 3.10 or newer. Use a fresh output directory each time.
The build needs the Go dependencies. The install test then uses a temporary
file proxy and the local download cache, with synthetic commit and tag data.

```sh
python3 scripts/package_cli.py "dev-$(git rev-parse HEAD | cut -c1-12)" --out dist
python3 scripts/check-install.py
(cd dist && sha256sum -c SHA256SUMS)
```

The packager reads every archive back, compares its contents to the build
inputs, checks the platform and version stamp and runs the native CLI.
Cross-compiled binaries still need native qualification. See
[installation](install.md) for verification and rollback.

## Decisions before any tag

- Approve distribution terms and attribution, review bundled dependencies
  for every target, and commit the reviewed root files `LICENSE` and
  `THIRD_PARTY_NOTICES`. Both must be nonempty regular files to build a
  beta. The check cannot assess completeness or legal suitability.
- Decide the audience and whether signing, notarization or provenance
  attestations are required. SHA-256 detects corruption. It cannot
  authenticate a download from an untrusted source.
- Require a protected tag rule limiting creation to the release owner and
  preventing updates and deletion. Confirm the repository permits the
  publish job's token to write releases. Qualify the exact reviewed main
  commit, including the runtime and native installs, and approve release
  notes before authorizing a tag. Keep main at that commit for the run.

## Publication boundary

Creation of the protected `v0.1.0-beta.1` tag on the qualified main commit
is the release action. **Do not create the tag for a rehearsal.** The tag
itself can make the module installable even if packaging later fails.

Only that tag creation in this repository enables the separate write job.
It downloads the build's artifact by ID, checks the manifest digest and the
five archives, and verifies the tag and main against the built revision.
It uploads the five archives and `SHA256SUMS` to a new draft, verifies the
uploaded digests and refs again, then publishes as a prerelease with latest
promotion disabled. No image is pushed.

On failure, check the workflow, current refs and release state first.
An interrupted upload can leave a draft, and a failed response to the last
request can leave a published release. Never assume an automatic rollback.
Do not publish a partial draft, overwrite assets or retarget a tag.
Have the release owner reconcile any draft or published assets before
retrying. If the source must change, review a new beta version separately.
