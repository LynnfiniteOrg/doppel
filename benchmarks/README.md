# End-to-end comparison benchmarks

Build the CLI once from the repo root and run with Python 3.11 or later.
The benchmark apps use only the standard library, disposable SQLite files and
local HTTP. No external accounts, service calls or model credentials are needed.

```sh
go build -o bin/doppel ./cmd/doppel
python benchmarks/bench.py --storage local-disk --output .doppel-bench/base.json
# Build the candidate with the same Go toolchain. Use the same benchmark files.
go build -o bin/candidate ./cmd/doppel
python benchmarks/bench.py --storage local-disk --binary bin/candidate \
  --baseline .doppel-bench/base.json --output .doppel-bench/candidate.json
```

On Windows use executable names ending in `.exe`. For a smoke test pass
`--iterations 1`. The default is five measured checks per scenario plus a
separate first check. Use a fresh output path to keep a baseline for later.
The storage label describes the temporary filesystem. Set the OS temp
directory separately to actually change it. Pin the same storage, power
profile, CPU, CLI build flags and Python version for both runs.

## Workloads

Each row is a separate application with its own schema, seed and HTTP
operations. The common transport launches a fresh pair of processes for each
comparison. App size is the number of primary seed rows. Scenario size counts
verified HTTP operations per side, excluding readiness checks.

| App | Tier | Seed rows | Small · 2 requests | Medium · 8 requests | Large · 32 requests |
|---|---|---:|---|---|---|
| Notes | Light | 100 | Edit and read, pin and read | — | — |
| Links | Light | 100 | Repeat visit, move alias | — | — |
| Warehouse | Medium | 10,000 | Return item, restock | Pick list, split delivery | — |
| Library | Medium | 10,000 | Borrow and return, extend loan | Reader list, batch renewal | — |
| Ledger | Large | 200,000 | Transfer, reversal | Split bill, settlement | Payroll, chargebacks |
| Tickets | Large | 200,000 | Hold and release, competing holds | Family booking, resale | Tour group, block cancellation |

The harness times wall clock from CLI invocation through exit, including
forking, startup, exercising both versions, diff and cleanup. It records
snapshot creation time and bytes separately. A first run may benefit from
OS caches. Subsequent samples use fresh forks of the same snapshot. The
starting case rotates across iterations. The JSON includes individual wall,
fork, run and diff timings, the suite and binary hashes and host metadata.

An unchanged comparison must exit successfully, complete every scenario step,
produce the expected HTTP coverage and write one audit row per operation on
both sides. For each app the harness also runs its first scenario against a
copy missing the audit write. Both sides must still return the expected
responses and Doppel must detect the change with exit 1. These six checks
are outside the timing samples. Missing coverage, a missed change or a
scenario failure stops the run.

## Tracking

The [performance workflow](https://github.com/LynnfiniteOrg/doppel/actions/workflows/performance.yml)
runs nightly at 02:27 UTC on one Linux runner and supports manual runs.
PRs touching the harness or issue helper get a one-iteration smoke run.
The full run keeps five measured samples per case. Reports are stored as
the **performance** artifact for 90 days and summarised in the run.

Nightly and manual main runs compare with the previous successful scheduled
run when the suite, environment and iteration count match. A warning means
the median reached the tier budget (500 ms, 3 s or 7 s) or increased by
at least **both 20% and 50 ms**. This is a review signal. Reproduce noisy
results on the same idle host before assigning a regression. Inspect
individual samples for outliers and record when the host is shared.

These fixtures exercise Python and SQLite. They complement the
[Booking benchmark](../scripts/bench-booking.mjs) and do not establish
performance for arbitrary production apps, PostgreSQL or remote execution.
