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
(cd examples/booking && npm ci --no-audit --no-fund)
node scripts/bench-booking.mjs --iterations 5 --binary "$work/before"
node scripts/bench-booking.mjs --iterations 5 --binary "$work/after"
```

The standard Booking benchmark includes snapshot setup and timings for individual commands. Its startup probe uses the checkout's Node shim for both binaries. The commands below use each binary's embedded shim, run the builds in alternating order, and exclude the first pair from the warm medians.

```sh
node scripts/bench-history.mjs --postgres "$work/before" "$work/after"
node scripts/bench-history.mjs --scale 20 "$work/before" "$work/after"
node scripts/bench-history.mjs --scale 64 "$work/before" "$work/after"
node scripts/bench-approvals.mjs --messages 3000 "$work/before" "$work/after"
python scripts/bench-queue.py --jobs 75000 "$work/before" "$work/after"
python scripts/bench-smtp.py --messages 2500 "$work/before" "$work/after"
node scripts/bench-setup-clock.mjs "$work/before" "$work/after"
node scripts/bench-live-clock.mjs "$work/before" "$work/after"
```

- **Booking with history** scales the number of rooms, users and bookings in a disposable copy of the demo. It uses the installed SDKs directly. Scale 20 produces 320,240 rows and scale 64 produces 1,024,768. The script prepares one snapshot and times `check --control=off` on two fresh forks. It compares coverage and call counts, then reads the same candidate-created pair of saved forks with both binaries and verifies the complete JSON reports. It also checks for the missing slot release after cancellation.
- **Newsletter approvals** sends batches through the local Mailgun fake and checks an explicit approval for each recipient. The final pass changes one subject in the expectations file and requires exactly one unmet rule and one unexpected message.
- **Queue transfers** moves jobs from a ready list to a busy list through the Upstash fake. The scenario checks each returned job and the complete destination order.
- **SMTP** sends a newsletter through the local SMTP fake. The check must record every delivery on both sides and find no difference.
- **Setup clock** measures the original million-read snapshot workload. A seed script uses the fixed time to filter one million synthetic credit records and writes 1,000 balances. Both builds must produce identical SQLite files and setup logs. The baseline at `09ccc23` already includes the fixed-time setup optimization.
- **Live clock** times `run` on fresh forks. One million reads occur during startup and another million span ten advancing requests. The scenario verifies each timestamp. Platforms without a matching native clock mapping use the file reader.

## Storage and interpretation

Larger Booking runs can use several GiB of disk space and memory in the baseline. For a separate Linux RAM-backed trial, use `--scale 128 --store-parent /dev/shm` with `bench-history.mjs` if the filesystem has sufficient space. This produces 2,049,536 rows. Run both binaries on the same filesystem and report RAM-backed results separately. A prepared snapshot excludes the initial seed. It still incurs the cost of creating fresh forks unless a pool has been explicitly warmed.

To measure checks using a prepared pool, pass `--pool` to `bench-history.mjs`. The script prepares four fresh forks per pair, including the warmup, and verifies that each check claims two. It reports the preparation time and disk usage separately. At scale 128, five measured pairs plus the warmup need about 11 GiB for the pool alone on a filesystem that copies each fork.

```sh
node scripts/bench-history.mjs --scale 128 --iterations 5 --pool "$work/before" "$work/after"
```

On Linux, try `DOPPEL_SQLITE_WRITEBACK=1` for checks that write to large SQLite databases on disk. When a fresh check copies a database of at least 16 MiB and has no `run.setup`, this asks the kernel to begin writing the copied pages while the app starts. It leaves SQLite's own synchronization in place. The hint is best effort and skips pooled and copy-on-write forks. It is off by default because read-only scenarios may otherwise write many pages that would have been discarded on cleanup.

```sh
DOPPEL_SQLITE_WRITEBACK=1 node scripts/bench-history.mjs --scale 128 "$work/before" "$work/after"
```

Keep the app version, dependency lockfile, database, seed, runtime and scenario set fixed. Retain the samples and compare medians over several pairs. Check the individual `cost.timings` fields if the result is flat. In particular, `app_start_ms` and `scenario_ms` include work done by the app and the scenario process. Database improvements have little effect when most time goes into those phases.

See [reading saved state](cli.md#reading-saved-state) for cache eligibility and fallback behavior. The benchmark scripts use synthetic data. The timings are workload specific.
