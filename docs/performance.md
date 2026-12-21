# Measuring app performance

Measure the command that a developer actually waits for. A warm `check` uses an existing snapshot, creates new forks, starts the app on each side and runs the scenario. A saved `diff` reads forks left by an earlier run. Its time excludes starting the app and running the scenario.

## Reproduce the comparisons

Build the original and candidate binaries on the same machine. This example uses a disposable copy of the public baseline and leaves the checkout in place. Use Go 1.26, Node.js 22.24 or newer and Python 3. The PostgreSQL example also needs the PostgreSQL binaries available to doppel.

```sh
work=$(mktemp -d)
mkdir "$work/baseline"
git archive 09ccc23 | tar -x -C "$work/baseline"
(cd "$work/baseline" && go build -o "$work/before" ./cmd/doppel)
go build -o "$work/after" ./cmd/doppel
(cd "$work/baseline/examples/booking" && npm ci --no-audit --no-fund)
(cd examples/booking && npm ci --no-audit --no-fund)
node scripts/bench-booking.mjs --iterations 5 --binary "$work/before" --app "$work/baseline/examples/booking"
node scripts/bench-booking.mjs --iterations 5 --binary "$work/after"
```

The standard Booking benchmark includes snapshot setup and timings for individual commands. Its startup probe uses the checkout's Node shim for both binaries. Older binaries need their own config because they reject newer options such as `start_early`.

## Full app checks

Compare the binary and app together using a separate disposable store for each. The script runs all scenarios with `--control=off` by default. It measures CLI wall time, alternates the order of each pair and excludes one warmup pair. It rejects changed output, calls or coverage, failed checks, stale snapshots, reused forks and unexpected extra traffic. Use it on deterministic apps with equivalent outputs.

```sh
python scripts/bench-full-check.py "$work/before" "$work/after" \
  --before-project "$work/baseline/examples/booking" --after-project examples/booking
```

Add `--config doppel.postgres.json` for PostgreSQL. To time only the default scenario, add `--scenario default`. To compare both builds with prewarmed forks, add `--before-pool 4 --after-pool 4` for two scenarios or set both sizes to 2 for one scenario. You can also set each store's parent directory with `--before-store-parent` and `--after-store-parent`. Report differences in storage or preparation alongside results. Snapshot creation is reported separately. The median with preparation includes the actual pool refill for each sample.

## Individual workloads

The commands below use each binary's embedded shim, run the builds in alternating order, and exclude the first pair from the warm medians.

```sh
node scripts/bench-history.mjs --postgres "$work/before" "$work/after"
node scripts/bench-history.mjs --scale 20 "$work/before" "$work/after"
node scripts/bench-history.mjs --scale 64 "$work/before" "$work/after"
node scripts/bench-approvals.mjs --messages 3000 "$work/before" "$work/after"
python scripts/bench-queue.py --jobs 75000 "$work/before" "$work/after"
python scripts/bench-smtp.py --messages 2500 "$work/before" "$work/after"
node scripts/bench-setup-clock.mjs "$work/before" "$work/after"
node scripts/bench-live-clock.mjs "$work/before" "$work/after"
python scripts/bench-scenario-requests.py "$work/before" "$work/after"
```

- **Booking with history** scales the number of rooms, users and bookings in a disposable copy of the demo. Both engines use the same installed SDKs and share the prepared bundle when available. The script disables early scenario startup for compatibility. Scale 20 produces 320,240 rows and scale 64 produces 1,024,768. The script prepares one snapshot and times `check --control=off` on two fresh forks. It compares coverage and call counts, then reads the same candidate-created pair of saved forks with both binaries and verifies the complete JSON reports. It also checks for the missing slot release after cancellation.
- **Newsletter approvals** sends batches through the local Mailgun fake and checks an explicit approval for each recipient. The final pass changes one subject in the expectations file and requires exactly one unmet rule and one unexpected message.
- **Queue transfers** moves jobs from a ready list to a busy list through the Upstash fake. The scenario checks each returned job and the complete destination order.
- **SMTP** sends a newsletter through the local SMTP fake. The check must record every delivery on both sides and find no difference.
- **Setup clock** measures the original million-read snapshot workload. A seed script uses the fixed time to filter one million synthetic credit records and writes 1,000 balances. Both builds must produce identical SQLite files and setup logs. The baseline at `09ccc23` already includes the fixed-time setup optimization.
- **Scenario requests** measures what doppel adds to one scenario request. A Node app answers from memory, and each build checks a scenario of one request and a scenario of 1,024. The script reports the difference in `scenario_ms` per extra request and rejects changed calls, coverage or output.
- **Live clock** times `run` on fresh forks. One million reads occur during startup and another million span ten advancing requests. The scenario verifies each timestamp. Platforms without a matching native clock mapping use the file reader.

## Storage and interpretation

Larger Booking runs can use several GiB of disk space and memory in the baseline. For a separate Linux RAM-backed trial, use `--scale 128 --store-parent /dev/shm` with `bench-history.mjs` if the filesystem has sufficient space. This produces 2,049,536 rows. Run both binaries on the same filesystem and report RAM-backed results separately. A prepared snapshot excludes the initial seed. It still incurs the cost of creating fresh forks unless a pool has been explicitly warmed.

To measure checks using a prepared pool, pass `--pool` to `bench-history.mjs`. The script prepares four fresh forks per pair, including the warmup, and verifies that each check claims two. It reports the preparation time and disk usage separately. At scale 128, five measured pairs plus the warmup need about 11 GiB for the pool alone on a filesystem that copies each fork.

```sh
node scripts/bench-history.mjs --scale 128 --iterations 5 --pool "$work/before" "$work/after"
```

On Linux, a fresh fork of a large SQLite database is copied and written back as follows. These steps apply when file copying is necessary. Copy-on-write forks skip them.

- When the largest file sits directly under `state/` and is 64 MiB to 1 GiB, doppel copies independent ranges of it in parallel. This also applies to `fork` and `pool warm`. The destination is only extended, so disk blocks are allocated as late as for an ordinary copy. It is used on ext4, XFS, Btrfs and tmpfs with at least six processors. At most two such files are mapped at once per process, each with up to six workers. A range that cannot be written, for example on a full disk, makes doppel copy the file again in the ordinary way.
- When a fresh check copies a database of at least 16 MiB and has no `run.setup`, doppel watches the database, its write-ahead log and its rollback journal during the run. Once the app has written to one of them, doppel asks the kernel to begin writing the copied pages, so that the checkpoint or commit that SQLite synchronizes next has less left to write. A run that only reads causes no such request, and an empty log created by reading does not count. The hint skips pooled and copy-on-write forks, and SQLite still handles its own synchronization.

Set `DOPPEL_SQLITE_WRITEBACK=0` to copy in the ordinary way without the hint. Set `DOPPEL_SQLITE_WRITEBACK=1` for checks that write to large SQLite databases on disk. It changes two things.

- The parallel copy preallocates the destination and runs on every filesystem that supports it, with four processors or more. Unsupported filesystems fall back to ordinary copying.
- The writeback hint no longer waits for a write. doppel asks the kernel to begin writing the copied pages while the app starts, which leaves the first commit less to wait for.

Preallocation can use more disk space for sparse files and read-only scenarios may write pages that would otherwise be discarded at cleanup. Check the slowest runs as well as the median on shared storage.

```sh
DOPPEL_SQLITE_WRITEBACK=1 node scripts/bench-history.mjs --scale 128 "$work/before" "$work/after"
```

Keep the app version, dependency lockfile, database, seed, runtime and scenario set fixed. Retain the samples and compare medians over several pairs. Check the individual `cost.timings` fields if the result is flat. In particular, `app_start_ms` and `scenario_ms` include work done by the app and the scenario process. Database improvements have little effect when most time goes into those phases.

When a single check fingerprints large inputs several times, doppel keeps up to 40 MiB of input data in memory. It rereads the file and compares every byte before reusing a digest. Changed inputs, files smaller than 1 MiB, files beyond that memory limit and operations with a scanning budget use the ordinary streaming hash. No digest is shared between commands.

See [reading saved state](cli.md#reading-saved-state) for cache eligibility and fallback behavior. The benchmark scripts use synthetic data. The timings are workload specific.

## Measurements for issue 22

These are warm CLI wall-clock medians on Ubuntu 24.04, Ryzen 7 3800X, Go 1.26.12, Node.js 22.24.0, PostgreSQL 16 and Python 3.12. Each full check runs both sides from fresh forks with automatic controls disabled. An existing snapshot is required. Installation, snapshot creation and the warmup pair are outside the measurements.

The first round compared the release at `09ccc23` with the engine changes, using the same synthetic workload on both sides. Five measured checks per build gave the following medians.

| Workload | Storage | Release | First round | Speedup |
| --- | --- | ---: | ---: | ---: |
| Booking, 2,049,536 rows | SSD | 13,614 ms | 1,669 ms | 8.2× |
| Booking, 2,049,536 rows | RAM | 12,796 ms | 1,152 ms | 11.1× |
| Upstash, 75,000 jobs | SSD | 16,205 ms | 1,035 ms | 15.7× |
| SMTP, 2,500 deliveries | SSD | 16,976 ms | 1,445 ms | 11.7× |
| Mailgun, 3,000 approvals | SSD | 26,874 ms | 976 ms | 27.5× |

The next round measured the additional effect of the updated CLI **and** the examples together. Each row compares an earlier performance build and its matching example with the final build and its matching example. Use `scripts/bench-full-check.py` as shown above. All stores below were on SSD, without a pool.

| Workload | Pairs | Earlier | Updated | Time saved |
| --- | ---: | ---: | ---: | ---: |
| Booking SQLite, default | 7 | 762 ms | 337 ms | 55.8% |
| Booking SQLite, both scenarios | 7 | 820 ms | 388 ms | 52.7% |
| Booking PostgreSQL, default | 7 | 1,030 ms | 512 ms | 50.3% |
| Booking PostgreSQL, both scenarios | 7 | 1,112 ms | 603 ms | 45.7% |
| Python Orders | 9 | 727 ms | 245 ms | 66.3% |

The two-scenario PostgreSQL check also took 517 ms with an unpooled RAM-backed store. Preparing four single-use forks in advance reduced the check itself to 503 ms, with a 572 ms median for refill and check together. Storage and pool preparation affect the result. These numbers do not establish a 10× improvement for ordinary full app checks.
