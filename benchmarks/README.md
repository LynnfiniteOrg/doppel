# End-to-end comparison benchmarks

The full run covers 24 [synthetic controls](#synthetic-controls) and 24
[application comparisons](#application-workloads). Use the controls to
isolate workload size and the applications to exercise real service code.

Build the CLI once from the repo root and run with Python 3.11 or later.
The 24 synthetic controls use only the standard library, disposable SQLite files and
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

## Synthetic controls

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

## Application workloads

The second suite runs 24 more comparisons against two applications in four
configurations. Each configuration has two small, two medium and two large
journeys. Booking uses the example service, actual provider SDKs and local
provider fakes. Ghost runs the pinned 6.77.0 release with a synthetic publication.
The Ghost database has 108 tables, 302 posts and pages, and 400 members.
Application size here includes the work of starting and running the stack.
Journey size reflects the work done, including fan-out and background jobs.
The summary reports observed app requests per side, including callbacks.

| Profile | Database | Small | Medium | Large | Budget |
|---|---|---|---|---|---:|
| booking | SQLite | Filter availability, retry signup | Pay and cancel, reject double booking | Rebook after refund, refund three of six bookings | 3 s |
| booking-pg | PostgreSQL 16 | Same | Same | Same | 3 s |
| booking-128x | SQLite | Same | Same | Same | 7 s |
| ghost | SQLite | Member signup, publishing webhook | Upload and resize an image, browse 16 pages | Send a newsletter to 400 recipients, paid checkout | 7 s |

Use Node 22.24.0 and PostgreSQL 16 on Linux to match CI. The installers
need network access. The checks run against local services with synthetic
data. Allow several GB of temporary space for the scaled database and forks.

```sh
go build -o bin/doppel ./cmd/doppel
(cd examples/booking && npm ci --no-audit --no-fund)
node examples/public/ghost/get-ghost.mjs .doppel-bench/apps/ghost
export DOPPEL_PG_BIN=/usr/lib/postgresql/16/bin
python benchmarks/applications.py --storage local-disk --output .doppel-bench/applications.json
```

Select individual profiles with repeated `--profile` arguments. Skip the
installers for unused apps. Use `--iterations 1` for a smoke run. Each check
uses `--control=off` for a consistent two-run comparison. Both runs must
complete with matching results, a fresh snapshot, observed database coverage,
no blocked hosts and the expected effects. The checks include payment
callbacks and invoice writes, duplicate rejection, stored recipient counts
and image dimensions. The runner also removes Booking's refund call and
disables Ghost's structured data in separate copies. It requires the missing
Stripe request, callback and email for Booking and the missing metadata on
11 pages for Ghost. These proofs run outside the samples.

The JSON records snapshot setup, counts per table, runtime versions, storage
label, CLI and fixture hashes, per-side timings (including startup, scenario
and teardown) and call counts. It excludes raw requests and database content.
These are local comparisons with fresh forks. They measure neither concurrent
user load nor external network latency.

### Reproduce the Booking inputs

For five alternating pairs of cold, warm and pooled checks against the release,
follow [Cold and warm Booking checks](../docs/performance.md#cold-and-warm-booking-checks).

Both SQLite sizes use the same seed (`doppel`), clock
(`2026-01-05T09:00:00Z`), 75-day window and ten slots per room per day.
The larger fixture opts into `--benchmark-128x` during snapshot setup.
The history benchmark passes the same flag with its chosen scale, for
example `--benchmark-20x`. The example keeps its original size by default.
Both comparison runners disable early scenario startup on the disposable
Booking copies so the reference and candidate use the same schedule.
To measure the current example with early startup enabled, use the
[full app check runner](../docs/performance.md#full-app-checks).

| SQLite seed | Rooms | Slots | Users | Bookings | SMS | Total |
|---|---:|---:|---:|---:|---:|---:|
| Ordinary | 12 | 9,000 | 2,000 | 5,000 | 0 | 16,012 |
| Scaled | 1,536 | 1,152,000 | 256,000 | 640,000 | 0 | 2,049,536 |

Use the same clean harness checkout for both binaries. The following uses
the release as the reference and HEAD as the candidate. Run from the root
after installing Booking dependencies. Choose a temporary directory on the
specified medium. The example assumes the checkout is on an SSD.

```sh
base=09ccc23b02e5b35d53957f9aa4a32c1cac8f5209
candidate=$(git rev-parse HEAD)
mkdir -p .doppel-bench
ref=$(mktemp -d)
git archive "$base" | tar -x -C "$ref"
(cd "$ref" && go build -o doppel ./cmd/doppel)
go build -o bin/doppel ./cmd/doppel
export TMPDIR="$PWD/.doppel-bench"
python benchmarks/applications.py --profile booking --profile booking-128x --storage ssd \
  --seed-only --binary "$ref/doppel" --revision "$base" --output .doppel-bench/base-ssd.json
python benchmarks/applications.py --profile booking --profile booking-128x --storage ssd \
  --seed-only --revision "$candidate" --output .doppel-bench/candidate-ssd.json
for f in .doppel-bench/base-ssd.json .doppel-bench/candidate-ssd.json; do
  jq '.commit, .environment, (.apps[] | {app,clock,seed,rows,seed_sha256})' "$f"
done
```

With Go 1.26.12, Linux amd64, Node 22.24.0 and Node SQLite 3.54.1 the
ordinary and scaled SQLite files had the following SHA-256 digests in order.
These include the WAL journal mode stored in the database header.

```text
b5b566a2b3e09d2125974ac4013aaf078645a4eb5f2106a34f15591f6e01aa61
cb1ac7243584aefbf377d7d2c0fcc45735fb129ddb32d7ba650c6734feac8710
```

Repeat from a second checkout of the candidate to verify the same rows and
hashes. For timings, omit `--seed-only` on both runs and pass
`--baseline .doppel-bench/base-ssd.json` to the candidate. For RAM runs,
use a sufficiently large tmpfs such as `TMPDIR=/dev/shm`, set `--storage ram`
and use separate files ending in `-ram.json`. The storage label alone does
not move the store. Application comparisons skip baselines when the selected
profiles, seed data or environment differ.

## Tracking

The [performance workflow](https://github.com/LynnfiniteOrg/doppel/actions/workflows/performance.yml)
runs nightly at 02:27 UTC on one Linux runner and supports manual runs.
PRs touching the harness, issue helper or application examples get a
one-iteration smoke run of the synthetic controls and ordinary Booking
on both backends. Nightly and manual runs include scaled Booking and Ghost.
Application reports are stored separately as `applications.json` and
`applications.md` alongside the synthetic `results.json` and `summary.md`.
The full run keeps five measured samples per case. Reports are stored as
the **performance** artifact for 90 days and summarised in the run.

Nightly and manual main runs compare with the previous successful scheduled
run when the suite, environment and iteration count match. A warning means
the median reached the tier budget (500 ms, 3 s or 7 s) or increased by
at least **both 20% and 50 ms**. This is a review signal. Reproduce noisy
results on the same idle host before assigning a regression. Inspect
individual samples for outliers and record when the host is shared.
