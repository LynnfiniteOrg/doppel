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

- Verify the [Apache 2.0 licence](../LICENSE) and review
  [third-party notices](../THIRD_PARTY_NOTICES) for the release inputs.
  With the exact Go version in `go.mod`, run `go mod verify` and
  `python scripts/third_party_notices.py --check`. If the inventory changes,
  run the script without `--check`, inspect the diff and commit the reviewed
  notices. The generator collects module-level texts for all five CLI
  targets. Review new embedded code and package-specific terms separately.
  The example app installs its own dependencies. Distribution of a container
  image would require a separate review of its contents.
- Decide the audience and whether signing, notarization or provenance
  attestations are required. SHA-256 detects corruption. It cannot
  authenticate a download from an untrusted source.
- Require a protected tag rule limiting creation to the release owner and
  preventing updates and deletion. Confirm the repository permits the
  publish job's token to write releases. Qualify the exact reviewed main
  commit, including the runtime and native installs, and approve release
  notes before authorizing a tag. Keep main at that commit for the run.

## Prepare repository rules

Merge the [PR check](ci-runner.md) before requiring it. Confirm that a
code PR and a docs-only PR each report `pr-check` from GitHub Actions
(app ID 15368). Review changes to workflow files and the selector carefully.
Avoid skip-CI commit directives on PRs because they can suppress the check.

Generate three [repository rulesets](https://docs.github.com/en/rest/repos/rules#create-a-repository-ruleset)
with the intended release owner's numeric GitHub user ID. For example, in
PowerShell, after confirming that `gh api user --jq .login` is the release owner,
run the following from the repository root. Use a fresh directory each time.

```powershell
$ownerId = gh api user --jq .id
$out = Join-Path $HOME 'doppel-rulesets'
python scripts/prepare-rulesets.py --release-owner-id $ownerId --out $out
```

Generation only writes local files. Keep them out of source control.
Review each payload before activation.

| File | Effect |
| --- | --- |
| `main.json` | Require a PR, resolved review threads and a passing, up-to-date `pr-check`. Zero approvals for a sole maintainer. Block deletion and force pushes. |
| `tag-create.json` | Only the named release owner can create tags matching `v*`. |
| `tag-freeze.json` | Block updates and deletion of those tags for everyone, including the release owner. |

### Activation by the release owner

With GitHub Free, activate the rules immediately after the separately approved
visibility change and before accepting contributions or pushing a tag.
Check existing repository and inherited rules first. Create only missing
rulesets. For each reviewed file, use the following command, replacing the
filename as needed. This command changes live settings.

```powershell
gh api --method POST -H 'X-GitHub-Api-Version: 2026-03-10' repos/LynnfiniteOrg/doppel/rulesets --input (Join-Path $out 'main.json')
```

Read back each ruleset by ID under `repos/LynnfiniteOrg/doppel/rulesets/{id}`.
Verify active enforcement, exact ref patterns, required check source and
bypass lists against the generated files. Verify effective branch rules under
`repos/LynnfiniteOrg/doppel/rules/branches/main`. Check that both tag rulesets
include `refs/tags/v*` with no exclusions and only the creation rule has a bypass.
Stop if the user exception is rejected or any rule is missing. Never
create the beta tag to test protections.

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
