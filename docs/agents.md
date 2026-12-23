# Using doppel from a coding agent

## Onboarding a repository

Check [compatibility and known limits](compatibility.md) for the app's listener, database and external services before running it.

If a repository does not have `doppel.json` yet, run `doppel init` once on the base checkout to inspect
the stack and draft `doppel.json` alongside starter seed and scenario stubs:

```sh
doppel init --dry-run --json   # preview detected stack, env wiring and planned files
doppel init --json             # create doppel.json and missing starter stubs safely
```

Review `manual_steps` in the JSON output and finish wiring any app-specific env vars, database
migrations, seed data, or scenario flows before running checks. Commit `doppel.json` and the seed
and scenario files on the base branch before creating agent worktrees (`git worktree add`), or copy
those files into an existing worktree when testing before committing, because `--code` must hold
its own copy of the config file with the same name.

## Setup

Keep a shared base checkout on the commit agents branch from and give each agent a separate worktree.
Point `--config` at the base app config and `--code` at the agent's app directory. Use `--base dir`
to override the base code. Checks share a self-refreshing snapshot but use isolated forks.

```sh
git worktree add ../agent-1 -b agent-1
doppel --config "$BASE/doppel.json" check --code ../agent-1 --scenario all --json
```

When many coding agents share one host, pre-warm forks and cap machine-wide concurrency so checks
don't contend on CPU, ports or Postgres shared memory:

- Set `pool.size` (or `DOPPEL_POOL_SIZE`; a check of one scenario uses four forks) or run `doppel pool warm --size N` after snapshotting so
  each `check` claims ready forks atomically instead of copying snapshot state on demand.
- Set `limits.max_concurrent_runs` (or `DOPPEL_MAX_CONCURRENT_RUNS` / `--max-concurrent-runs`) so
  concurrent `run` and `check` invocations queue cleanly without thrashing the machine.
- Inspect `cost` in `run`, `diff` and `check` `--json` outputs (and disk/pool fields in `list --json`, or the local dashboard) to
  spot queue waits, pooled vs direct clones, and peak disk consumption.

## Reading the result

| Exit | Meaning and action |
|---|---|
| `0` | Behavior matched or satisfied `--expect`. Read `warnings`, which name scenarios that got only error responses or may have outlived a login, and check the statuses in `coverage.endpoints` for each scenario. |
| `1` | Start with `summary.top` (ranked changes across exit codes, blocked calls, fakes, responses, database tables, and files), then inspect the corresponding full entries in `scenarios[].diff` and compare `base.exit_code` with `branch.exit_code`. With `--expect`, inspect `expectations.unexpected` and `expectations.unmet` instead of `summary.top`. |
| `2` | Read `error.code`, `check.summary.top` (when `check` is present), and each `check.scenarios[].error`. Fix the failure before claiming verification. `scenario_failed` means the scenario failed on both sides, and `control_failed` means it ended differently in two runs of the base code. Neither one compared your change. |

Review top-level and diff `warnings`. Even on exit `0`, confirm `coverage.tables_observed` is `true`
and check `coverage.untouched_tables` and `coverage.unused_fakes` — if the code you edited maps to
untouched paths or tables, expand scenarios before treating exit `0` as proof. See
[CLI fields](cli.md).

## When behavior changed

Fix bugs and rerun. For intended changes, review and save the JSON report, then rerun with
`--expect expected.json`. Use [manual rules](cli.md#expected-changes) for narrower approval.
Commit the approval with the change. Use `--control=auto` for residual nondeterminism and report `diff.noise`.

## The hand-off

Include the command, exit code, `--format markdown` report (which includes `Summary` when behavior
changed without `--expect`, and `Coverage` when coverage is non-empty), any coverage gaps relevant to
the change, approval files, warnings and noise.

## Instructions to give an agent

Add the command above with the actual paths to `AGENTS.md` or `CLAUDE.md`. Require coverage of the
changed behavior, review of `summary.top` (or `expectations.unexpected`/`unmet` with `--expect`) and
every approved finding, and the hand-off above. Claude Code can use the
[packaged skill](../integrations/claude-code).
