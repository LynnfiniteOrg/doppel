---
name: doppel-check
description: Check what a code change does to the running app with doppel before handing work off. Use when finishing a change to an app that has a doppel.json, or when asked to verify behavior, compare a branch with main, or produce a behavior report.
---

# Check behavior with doppel

doppel runs the app's scenarios against the base code and your code on copies of the same
snapshot, and reports what your code did differently: database rows, files, outbound calls,
emails, responses. Full reference: `docs/agents.md` and `docs/cli.md` in the doppel repository.

## 1. Find the paths

- `BASE`: the base checkout's app directory (the one with `doppel.json`). The project's
  `AGENTS.md` or `CLAUDE.md` should name it. If it doesn't, ask; don't guess, and don't use your
  own worktree as the base.
- If the repository does not have `doppel.json` yet, run `doppel init --dry-run --json` then
  `doppel init --json` on the base checkout, complete its `manual_steps`, and commit (or copy into
  your worktree before checking) `doppel.json` plus its seed and scenario files so both checkouts
  have the config.
- `CODE`: the app directory in your worktree, holding its own `doppel.json`.

## 2. Run the check

```sh
doppel --config "$BASE/doppel.json" check --code "$CODE" --scenario all --control=auto --json > doppel-check.json
echo "exit $?"
```

It can take a minute or more: it builds or reuses a snapshot, then runs every scenario twice. Run
it once and read the file; don't re-run it to read different parts.

## 3. Act on the exit code

- **0: same behavior.** Read `.warnings` first: a scenario that got only error responses, or whose
  login may have expired, compared little. Inspect `.coverage` (`endpoints`, `tables_observed`, `tables`,
  `untouched_tables`, `fakes`, `unused_fakes`). Confirm `tables_observed` is `true` before trusting
  `untouched_tables`; if your change sits in untouched endpoints, tables, or fakes, expand scenario
  coverage before claiming verification; otherwise report the scenarios and coverage checked.
- **2: doppel couldn't finish.** Read `.error.code` and `.error.message`, `.check.summary.top` (when
  `.check` is present), and each `.check.scenarios[].error`. Fix the cause (a failing setup, an app
  that won't start) if it is in your change; otherwise report it. Never describe the change as verified.
  - `scenario_failed`: the scenario failed on both sides. Read `base.output` and
    `branch.output` in `.check.scenarios[]` and fix the scenario or its setup.
  - `control_failed`: the scenario ended differently in two runs of the base code. Make it give the
    same result every time. Until then its differences prove nothing.
- **1: behavior changed.** When using `--expect`, read `.expectations.unexpected` and
  `.expectations.unmet` (since `.summary` reflects the raw diff). Otherwise read `.summary.top` first
  to orient across all scenarios, then inspect the detailed entries in `.scenarios[].diff`
  (`database`, `files`, `calls`, `emails`, `responses`, `blocked`, `setup`) and `.coverage`. Also
  compare `base.exit_code` with `branch.exit_code`: a scenario that now fails is a regression
  whatever the diff says. Then sort every difference:
  - **A bug you introduced:** fix it and go back to step 2.
  - **Exactly what you were asked to change:** approve it (step 4).
  - **Listed in `diff.noise`, or a value that changes run to run:** not yours; mention it.
  - **Anything you can't explain:** treat it as a bug. Never approve it.

## 4. Approve intended changes

If every remaining difference is intended, the saved report is the approval:

```sh
cp doppel-check.json doppel-expected.json
doppel --config "$BASE/doppel.json" check --code "$CODE" --scenario all --control=auto --expect doppel-expected.json --json
```

Exit 0 means only those changes happened, all of them. If only some differences are intended,
write `expect` rules for just those (one row, column, call, email or response field each; format
under "Expected changes" in `docs/cli.md`) instead of saving the whole report. Keep
`doppel-expected.json` with your change so the reviewer sees what you claimed.

## 5. Hand off

Finish with the Markdown report and a sentence per difference saying why it is intended:

```sh
doppel --config "$BASE/doppel.json" check --code "$CODE" --scenario all --control=auto --format markdown [--expect doppel-expected.json]
```

Include any warnings (stale snapshot, noise) the report lists.
