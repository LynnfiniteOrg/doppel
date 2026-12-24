# Install doppel

## One-command install with Go

With Go 1.26.5 or newer and Git read access to `LynnfiniteOrg/doppel`,
`go install` builds the CLI without a checkout.
Replace `COMMIT` below with a **full 40-character commit ID** from a maintainer
or a reviewed commit. Avoid a moving branch or `@latest`.

If Go already treats `github.com/LynnfiniteOrg` as private and your Go bin
directory is on `PATH` with no existing `doppel`, install in one command.

```sh
go install -trimpath github.com/LynnfiniteOrg/doppel/cmd/doppel@COMMIT
```

Run `doppel version --json` and compare the version suffix to the first
12 characters of the commit ID. For first-time setup or a side-by-side
upgrade, use the platform instructions below instead.

The examples assume default proxy settings. If you already manage
`GOPRIVATE`, `GONOPROXY` or `GONOSUMDB`, preserve existing patterns and
ensure all three cover `github.com/LynnfiniteOrg` before installing.
Keep public dependency verification enabled. Git must be able to read the
private repository without an interactive prompt.

### macOS and Linux (x64 or ARM64)

```sh
rev=COMMIT
bin="$HOME/.local/share/doppel/$rev"
mkdir -p "$HOME/.local/share/doppel" && mkdir "$bin" &&
  GOPRIVATE=github.com/LynnfiniteOrg GOBIN="$bin" \
  go install -trimpath "github.com/LynnfiniteOrg/doppel/cmd/doppel@$rev"
```

After a successful install, check the exact executable.

```sh
go version -m "$bin/doppel"
"$bin/doppel" version --json
```

### Windows PowerShell (x64)

```powershell
$rev = 'COMMIT'
$bin = Join-Path $HOME ".local\share\doppel\$rev"
if (New-Item -ItemType Directory -Path $bin -ErrorAction Stop) {
    $oldPrivate, $oldBin = $env:GOPRIVATE, $env:GOBIN
    try {
        $env:GOPRIVATE = 'github.com/LynnfiniteOrg'
        $env:GOBIN = $bin
        go install -trimpath "github.com/LynnfiniteOrg/doppel/cmd/doppel@$rev"
        if ($LASTEXITCODE -ne 0) { throw 'Go install failed' }
    } finally {
        $env:GOPRIVATE, $env:GOBIN = $oldPrivate, $oldBin
    }
}
```

After a successful install, check the exact executable.

```powershell
go version -m "$bin\doppel.exe"
& "$bin\doppel.exe" version --json
```

## Verify, upgrade or roll back

In the `go version -m` output, look for the `mod` line with
`github.com/LynnfiniteOrg/doppel`. For an untagged commit the Go version
ends with the first 12 characters of the commit ID. Check that the JSON
`version` matches that module version. Older revisions report `dev` even
when installed by Go, so use the module line for those. Local checkout
builds still report `dev`.

Run the verified binary by its full path. To use the short name in just
this terminal, run `export PATH="$bin:$PATH"` or, in PowerShell,
`$env:Path = "$bin;$env:Path"`. Check `doppel version --json` again.

To upgrade, repeat the install with a new reviewed commit. The examples
refuse an existing directory. Switch paths only after verification. To
roll back, use the earlier directory. If an install fails, choose a fresh
directory for the retry.

### When upgrading changes results

**The fake Stripe follows Stripe's [test cards, holds and API versions](fakes/stripe.md#test-cards) more closely.**
Snapshots and forks from before still open, and payments already in them don't
change. **Rebuild a snapshot with `doppel snapshot base --replace`** if its seed
attaches a failing or 3D Secure test card, or creates a payment with
`capture_method=manual`. Older versions didn't save either, so such a card keeps
paying and such a payment is charged at once.

New requests can give different results on both sides:

- Cards that Stripe declines, blocks or sends to 3D Secure used to pay. They no
  longer do, and a payment method that doesn't exist is refused. If your seed
  relied on one, use `pm_card_visa`.
- `capture_method=manual` used to charge at once. It now holds the money until
  you capture it.
- Webhooks carry a real `api_version` instead of `doppel-fake`, and payment
  intents and charges have a few more fields. Approvals saved for `--expect`
  that contain them no longer match. Review the new report and save it again.

**`check` now also tests requests that land in the same second**, unless
`doppel.json` sets `clock_step`. It runs each scenario a second time on both
sides [with the clock standing still](config.md#requests-in-the-same-second), so:

- A check can report a bug that it used to miss. Those are marked "only when
  requests share the same second".
- A check takes longer and makes four forks per scenario instead of two. If you
  warm a pool, double its size.
- If your `doppel.json` sets `clock_step` to `"1s"` only because that is the
  default, remove it to get these runs.
- To keep checks as they were, set `"clock_step": "1s"`.

**The clock now moves one second per request by default.** It used to stay
fixed unless `clock_step` was set, which could hide a change to code that
reads the newest row. In a project without `clock_step`, setting only
`clock` doesn't keep it fixed:

- Snapshots rebuild on the next `check` and report `config clock_step added`.
- Approvals saved for `--expect` that contain times no longer match. Review
  the new report and save it again.
- Snapshots made with `--record` are reported as stale. Record them again.
  A recorded reply is matched on the exact request, so an app that sends the
  current time to a recorded service needs `"clock_step": "0s"`.
- A scenario with many requests can now reach the expiry of a login or code
  and get `401` on both sides. See [long scenarios](config.md#a-clock-that-steps).

To keep the old behaviour, including existing snapshots, recordings and
approvals, set `"clock_step": "0s"`. Projects that already set `clock_step`
keep their step. For them, only [Socket.IO polls, event streams](config.md#a-clock-that-steps)
and emails injected with `/_doppel/inbound` change. Polls and streams no longer
move the clock or shift later random IDs, and injected emails now do. If your
seed uses any of them, rebuild with `doppel snapshot base --replace`. Add
`--record` if the snapshot has HTTP recordings, or they are lost.

## Prebuilt CLI

Each beta archive includes `LICENSE` and `THIRD_PARTY_NOTICES`. The manual
package workflow produces a short-lived `binaries` artifact for testing
without Go. **Do not redistribute development builds.** A manual run cannot
publish a release, even when run on a tag.

1. Check the repository, workflow and full commit of the trusted run.
   Unpack its artifact in a fresh directory. For a published beta, get
   the five CLI archives and `SHA256SUMS` from that exact GitHub prerelease.
   Choose `darwin` for macOS, `linux` for Linux or `windows` for Windows.
   Choose `amd64` for x64 or
   `arm64` for ARM64. Windows packages are x64 only.
2. Before extracting the inner archive, run `sha256sum -c SHA256SUMS`
   on Linux or `shasum -a 256 -c SHA256SUMS` on macOS. On Windows run
   `Get-FileHash -Algorithm SHA256 .\*.zip` and compare the digest to
   the matching line in `SHA256SUMS`. Stop on any mismatch. Checksums in
   the same artifact detect corruption. They don't authenticate its origin.
3. Extract the matching archive into an empty directory. Run
   `./doppel version --json` or `.\doppel.exe version --json` inside the
   extracted folder. Expect `dev-` followed by the first 12 commit characters
   for a manual run, or the exact tag for a prerelease.

The CLI doesn't include the isolated runtime for TCP-only apps. See
`docs/runtime.md` in the repository for build instructions.

## After beta publication

Once a maintainer confirms the planned `v0.1.0-beta.1` prerelease is
available, you can also install it with Go using the same prerequisites.

```sh
go install -trimpath github.com/LynnfiniteOrg/doppel/cmd/doppel@v0.1.0-beta.1
```

Check for the full tag in the version output. A tag alone doesn't grant
private repository access.
