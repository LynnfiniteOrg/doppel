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

## Cold and warm Booking checks

Use the two [pinned SQLite inputs](../benchmarks/README.md#reproduce-the-booking-inputs) to measure the engine against the release. The following commands use the same `work` directory and Booking dependencies as above. They build the exact candidate measured below. To test another commit, set `candidate` to its full SHA. Use the same harness checkout for both binaries.

```sh
candidate=da29f5e89e93701b0640e99531c735e26b5e7b6e
mkdir "$work/candidate"
git archive "$candidate" | tar -x -C "$work/candidate"
(cd "$work/candidate" && go build -o "$work/after" ./cmd/doppel)
# Choose a temporary directory on the stated medium. Here the checkout is on SSD.
mkdir -p .doppel-bench
export TMPDIR="$PWD/.doppel-bench"
unset DOPPEL_EPHEMERAL_DIR DOPPEL_SQLITE_WRITEBACK
for profile in booking booking-128x; do
  python benchmarks/booking_pairs.py "$work/before" "$work/after" \
    --candidate "$candidate" --iterations 5 --storage ssd --profile "$profile" \
    > "$work/$profile-ssd.json" || exit 1
done
```

Allow several GiB of free memory and disk for the large release build. It seeds 2,049,536 rows six times per binary. For a separate RAM run, use a large enough tmpfs for `TMPDIR`, change the storage label to `ram` and write separate reports. The label only describes the medium.

Each pair runs both binaries in turn, reversing their order each time. Both use the same Booking app, prepared provider bundle, default scenario and `--control=off`. Early scenario startup is disabled for release compatibility. Each build gets its own empty store per pair and runs three full CLI checks.

1. **Cold** builds the snapshot as part of the check. This measures a fresh store with normal OS caching.
2. **Warm** reuses that snapshot and creates fresh forks.
3. **Pooled** prepares two forks with `pool warm` and consumes both. A build that also checks with the [second clock](#the-second-clock) copies its other two forks. The report shows the check alone, pool preparation and their sum for each sample.

The runner checks table counts, snapshot hashes, fresh forks, unchanged output, calls and coverage. Both builds must detect a missing refund during the excluded warmup pair. Each JSON report keeps that pair separately and gives the median, minimum and maximum of five measured pairs. Speedup is the release median divided by the candidate median. The 10× target is one tenth of the release median for the same workload and mode.

### Booking results on SSD

The large warm check reached **16.53×** by median, with four of five pairs above 10×. The large cold check reached **1.36×**. Building the snapshot alone took 91.5 seconds on the candidate, well above the 12.6-second target for the entire cold check. On ordinary Booking, the app and scenario still accounted for 368 ms of a 401 ms warm check.

These measurements compare release `09ccc23` with `da29f5e` on one shared Ubuntu 24.04 amd64 host with a Ryzen 7 3800X, 32 GiB RAM and an ext4 NVMe SSD. Both used Go 1.26.12, Node.js 22.24.0, Node SQLite 3.54.1 and Python 3.12.3. Both SQLite hashes matched the pinned inputs. The host experienced varying memory pressure and swap activity, especially during the excluded large warmup. The large warm speedups ranged from 6.64× to 20.27× across pairs.

Times are medians in milliseconds with minimum and maximum in parentheses. The target column gives the maximum median for 10×. Each pooled total includes that sample's actual preparation time before taking the median.

| Rows | Check | Release | Candidate | Speedup | 10× target |
|---:|---|---:|---:|---:|---:|
| 16,012 | Cold | 1,732.5 (1,665.7–1,765.5) | 1,358.2 (1,344.9–1,453.9) | 1.28× | 173.3 |
| 16,012 | Warm | 642.4 (614.1–653.9) | 400.9 (393.2–420.0) | 1.60× | 64.2 |
| 16,012 | Pooled | 626.1 (622.6–638.3) | 404.2 (366.1–412.4) | 1.55× | 62.6 |
| 16,012 | Pool preparation | 20.7 (20.4–22.5) | 18.6 (16.1–19.4) | — | — |
| 16,012 | Pooled with preparation | 646.8 (643.2–660.8) | 423.6 (382.3–431.1) | 1.53× | 64.7 |
| 2,049,536 | Cold | 125,540.6 (108,606.5–133,136.3) | 92,455.8 (77,722.7–94,086.6) | 1.36× | 12,554.1 |
| 2,049,536 | Warm | 16,539.0 (15,219.5–20,278.7) | 1,000.5 (932.2–2,292.7) | 16.53× | 1,653.9 |
| 2,049,536 | Pooled | 15,030.8 (14,102.8–17,737.2) | 814.4 (717.4–1,669.6) | 18.46× | 1,503.1 |
| 2,049,536 | Pool preparation | 1,097.2 (730.9–1,203.8) | 496.4 (385.9–836.5) | — | — |
| 2,049,536 | Pooled with preparation | 16,094.1 (14,833.6–18,941.0) | 1,217.8 (1,200.3–2,506.1) | 13.22× | 1,609.4 |

The CLI reports these phase medians in milliseconds, shown as release → candidate. Run time includes app startup, scenario execution and state capture. Diff time covers the comparison within the check. The phases exclude some CLI work and cleanup, and their medians need not add up to the wall median.

| Rows | Check | Snapshot | Forks | Run | Diff |
|---:|---|---:|---:|---:|---:|
| 16,012 | Cold | 1,108 → 965 | 10 → 9 | 486 → 362 | 6 → 1 |
| 16,012 | Warm | 0 → 0 | 9 → 10 | 518 → 368 | 3 → 1 |
| 16,012 | Pooled | 0 → 0 | 1 → 2 | 517 → 381 | 6 → 1 |
| 2,049,536 | Cold | 107,897 → 91,455 | 755 → 313 | 10,968 → 576 | 12 → 1 |
| 2,049,536 | Warm | 0 → 0 | 1,202 → 330 | 10,764 → 590 | 16 → 1 |
| 2,049,536 | Pooled | 0 → 0 | 0 → 2 | 10,657 → 698 | 16 → 1 |

The separate `bench-booking.mjs --iterations 5` reproduction above gave ordinary check medians of 1,007.5 ms (984.5–1,098.9) and 353.5 ms (328.0–378.5). Those runs use each revision's own app and scheduling defaults. The paired table holds the app and scheduling constant.

A second run with `node scripts/bench-history.mjs --scale 128 --iterations 5 "$work/before" "$work/after"` reused one snapshot across all five pairs. The warm check went from 16,679 ms (15,454–22,001) to 1,137 ms (1,026–1,231), or **14.67×**. All five pairs cleared 10×. Both binaries detected the planted unreleased slot. Separately, comparing the same saved forks took 11,416 ms (10,676–12,875) and 127 ms (106–522). This standalone diff excludes the app run.

### Verify missing refunds

Use the same release binary, dependencies and SSD temporary directory as above. Build the candidate at `4a3440c` to reproduce the refund comparison.

```sh
candidate=4a3440c884e88107df1b5f612c5f1feee9153a2f
mkdir "$work/refund-candidate"
git archive "$candidate" | tar -x -C "$work/refund-candidate"
(cd "$work/refund-candidate" && go build -o "$work/refund-after" ./cmd/doppel)
for profile in booking booking-128x; do
  python benchmarks/booking_pairs.py "$work/before" "$work/refund-after" \
    --candidate "$candidate" --refunds --iterations 5 --storage ssd --profile "$profile" \
    > "$work/$profile-refunds.json" || exit 1
done
```

Each build creates its own snapshot with one cold check. The runner reads both databases to verify matching hashes before warmup, which can warm the filesystem cache. It excludes one warmup pair and alternates the starting build for five pairs. Each pair covers unchanged code and a copy missing the Stripe refund. Each `check --control=off --keep` runs the default scenario on two fresh forks. The same binary then runs `diff` on those forks before the runner removes them. Saved timings exclude the app run and fork cleanup.

Cancellation must succeed on both sides. Clean checks and saved comparisons must exit 0 with no differences. The altered case must exit 1 with exactly three effects present only on the original side, in both reports.

- The local Stripe request `POST /v1/refunds`.
- The `charge.refunded` webhook at `POST /webhooks/stripe`.
- The email with subject `Refund issued`.

For the large fixture, `summary.<case>.latency` compares the candidate's median full check against 7,000 ms and reports the remaining gap in milliseconds. The 10× goal uses the release median separately for full checks and saved comparisons. Refund mode records its single cold check separately. Without `--refunds`, the runner reports the seven-second gap for each of the cold, warm and pooled check medians.

#### Refund results on SSD

Release `09ccc23` and candidate `4a3440c` matched both pinned SQLite hashes on the same Linux host and toolchain as the cold and warm comparison above. Across both builds and sizes, all 20 measured clean checks and their 20 saved comparisons were empty. All 20 altered checks and their 20 saved comparisons found exactly the three missing effects.

Times are medians in milliseconds with minimum and maximum in parentheses. The shared host saw memory pressure and swapping. Release timings were particularly variable, so the ratios describe this run only.

| Rows | Input | Release check | Candidate check | Check speedup | Saved diff, release → candidate |
|---:|---|---:|---:|---:|---:|
| 16,012 | Clean | 661 (639–674) | 430 (425–434) | 1.54× | 141 → 20 |
| 16,012 | Missing refund | 942 (940–956) | 670 (654–672) | 1.41× | 137 → 20 |
| 2,049,536 | Clean | 33,777 (31,864–36,687) | 1,222 (906–2,683) | 27.63× | 39,723 → 107 |
| 2,049,536 | Missing refund | 41,768 (33,083–49,065) | 1,799 (1,552–2,784) | 23.21× | 37,342 → 110 |

All ten large candidate checks finished within seven seconds, leaving **zero gap** for both warm medians. The single large cold check took 94.36 s, including 93.18 s for snapshot creation, leaving an 87.36 s gap. Ordinary checks remained below 10×.

## Full app checks

Compare the binary and app together using a separate disposable store for each. The script runs all scenarios with `--control=off` by default. It measures CLI wall time, alternates the order of each pair and excludes one warmup pair. It rejects changed output, calls or coverage, failed checks, stale snapshots, reused forks and unexpected extra traffic. Use it on deterministic apps with equivalent outputs.

```sh
python scripts/bench-full-check.py "$work/before" "$work/after" \
  --before-project "$work/baseline/examples/booking" --after-project examples/booking
```

Add `--config doppel.postgres.json` for PostgreSQL. Use `--control always` to run and verify three fresh forks per scenario, including the control, plus two more in a build with the [second clock](#the-second-clock). To time only the default scenario, add `--scenario default`. With controls off, to compare both builds with prewarmed forks, add `--before-pool 4 --after-pool 4` for two scenarios or set both sizes to 2 for one scenario. Double the size for a build with the second clock. You can also set each store's parent directory with `--before-store-parent` and `--after-store-parent`. Report differences in storage or preparation alongside results. Snapshot creation is reported separately. The median with preparation includes the actual pool refill for each sample.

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

To measure checks using a prepared pool, pass `--pool` to `bench-history.mjs`. The script prepares eight fresh forks per pair, including the warmup, and verifies that each check claims all the forks it needs: two, or four with the second clock. It reports the preparation time and disk usage separately. At scale 128, five measured pairs plus the warmup need about 22 GiB for the pool alone on a filesystem that copies each fork.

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

## The second clock

By default `check` runs each scenario on both sides twice at once, with the clock moving and [standing still](config.md#requests-in-the-same-second). When only the second pair differs, it runs that pair twice more, and another three times before it reports a difference. Medians of 12 checks (8 threads) and 8 checks (4 threads) on a Ryzen 7 3800X under Linux, before and after this was added:

| Check of unchanged code | 8 threads | 4 threads |
|---|---|---|
| Small Node app, SQLite | 319 → 386 ms | 253 → 356 ms |
| Booking, SQLite | 321 → 426 ms | 366 → 605 ms |
| Booking, two scenarios | 411 → 672 ms | 603 → 1192 ms |
| Booking, PostgreSQL | 469 → 630 ms | 594 → 983 ms |

| Check that finds a same-second bug | 8 threads | 4 threads |
|---|---|---|
| Booking, SQLite | 333 → 1435 ms | 401 → 2254 ms |
| Booking, PostgreSQL | 500 → 2164 ms | 629 → 3550 ms |
| App that waits 3 s to start | not measured | 3268 → 10356 ms |

An app that spends its time waiting costs little extra when nothing differs. On a machine whose processors are already busy, expect up to twice the time. Commands in `run.setup` take turns in a checkout, so they run twice as often too. To go back to one clock, set `clock_step`.

## RAM-backed check forks

A check without `--keep` deletes its forks when it finishes, so on Linux their SQLite state does not need to reach the disk. Set `DOPPEL_EPHEMERAL_DIR` to an absolute path on a RAM-backed filesystem, for example `/dev/shm`, to place those forks there. It is off by default.

```sh
DOPPEL_EPHEMERAL_DIR=/dev/shm doppel check --code ../branch
```

- doppel creates `doppel-<uid>` in the directory with mode `0700`, and one subdirectory and lock file per check, named after a hash of the store path and a random token. Several stores and several concurrent checks can share the directory. If `doppel-<uid>` belongs to another user or is readable by others, the setting is not used.
- Each fork is copied there only if the filesystem then still has a tenth of its size free, plus a quarter of the fork's size, at least 64 MiB, for the run's own writes. Copies already in progress count. A fork that does not fit is created in the store as usual, so one check can use both places.
- The setting applies to forks that `check` copies from a SQLite snapshot. Forks claimed from a pool stay in the store, as do all forks of a store that clones files copy-on-write. `pool warm`, `fork` and `run` ignore the setting, because their forks can live long. PostgreSQL forks stay in the store: their clusters already run without synchronous writes, and a data directory takes more memory than the database it holds.
- `check --keep` creates its forks in the store. When a check keeps forks because a scenario could not run, the check was interrupted or a fork could not be removed, doppel copies them into the store before it reports them, and `diff`, `run`, `fork` and `rm` use them like any other fork. Run directories in the report always name the fork's place in the store.
- The check removes its directory on every exit, including after SIGINT or SIGTERM. A process killed outright leaves its directory behind. The next check that uses the setting, or `prune`, removes directories whose lock no process holds, without touching other checks that are still running.
- If the directory is missing, relative or unusable, or on a system other than Linux, the check adds a warning and uses the store. The setting is not passed into `runtime.image` containers.

While a check runs, its forks in that directory do not appear in `doppel list` or in the dashboard's live runs, and another doppel process cannot open them. The forks use memory until they are removed. A run that fills the filesystem fails as it would on a full disk. Report timings with the setting separately from default results.

The following figures come from `bench-history.mjs` on the reference host described below, with Node.js 26.15 and an ext4 SSD store without reflinks. Medians of alternating pairs; the slowest ephemeral runs took 557 ms and 698 ms. Each row compares the same build with and without `DOPPEL_EPHEMERAL_DIR=/dev/shm`. The last column puts the whole store in `/dev/shm` without the setting, for reference.

| Booking rows | Pairs | Store | `/dev/shm` forks | Store in `/dev/shm` |
| ---: | ---: | ---: | ---: | ---: |
| 1,024,768 | 7 | 614 ms | 540 ms | 541 ms |
| 2,049,536 | 5 | 946 ms | 675 ms | 675 ms |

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

The first build of the third round changed only the CLI. Each row compares `main` at `98ca806` with `3bec6cd` on the same example checkout, using `scripts/bench-full-check.py` with 15 measured pairs on Node.js 26.15.1 and an unpooled SSD store. The newer build was faster in all 15 pairs of every row.

| Workload | `98ca806` (range) | Third round (range) | Time saved |
| --- | ---: | ---: | ---: |
| Booking SQLite, default | 352 ms (332–374) | 323 ms (298–338) | 8.2% |
| Booking SQLite, both scenarios | 377 ms (368–399) | 340 ms (324–349) | 9.9% |
| Booking PostgreSQL, both scenarios | 600 ms (582–612) | 502 ms (483–550) | 16.3% |
| Python Orders | 236 ms (225–259) | 183 ms (175–196) | 22.4% |
| Booking SQLite, both scenarios, loader prepared for another Node.js | 472 ms (455–505) | 336 ms (325–358) | 28.7% |
| Booking PostgreSQL, both scenarios, loader prepared for another Node.js | 685 ms (656–732) | 502 ms (491–518) | 26.7% |

Booking's `.providers/typescript.json` only applies to the Node.js version that built it. The last two rows ran Node.js 26 against files prepared under Node.js 22, so the example compiled its TypeScript in every process on `98ca806`. Run `node build-providers.mjs` after changing Node.js versions, and check that file's `node` field before comparing results across versions. The [Node compile cache](#node-compile-cache) is why the third-round build does not depend on it.

For large SQLite state with default settings, a fresh unpooled check on SSD went from 816 ms (797–828) to 611 ms (592–658) at 1,024,768 rows and from 1,253 ms (1,107–1,792) to 995 ms (955–1,144) at 2,049,536 rows, in five of five pairs each, with `node scripts/bench-history.mjs --scale 64` and `--scale 128`.

What is left in a small check is mostly the app and the scenario. In one Booking arm on Node.js 26, the app needs about 50 ms to listen without doppel, its first business request spends about 82 ms loading provider SDKs, and its shutdown handler spends 22–33 ms synchronizing SQLite. doppel's own work between the scenario's requests is 2–4 ms per arm. A 10× reduction of an ordinary full app check is therefore out of reach without reusing work across fresh processes, which these checks deliberately avoid.

### Combined third-round checks

The combined CLI at `2f66c9e` includes parallel control runs, the new diff engine and the shutdown fix. On Linux amd64 with Go 1.26.12, Node.js 26.15.1, PostgreSQL 16 and Python 3.12, the combined build won all 11 alternating pairs in each row. These are median wall times for `scripts/bench-full-check.py --iterations 11` on the same checkout and an unpooled SSD store, after one warmup pair. The keep-alive benchmark below ran concurrently, mostly waiting on the old build's shutdown timeout.

| Workload | `98ca806` | Combined | Time saved |
| --- | ---: | ---: | ---: |
| Booking SQLite, both scenarios | 388 ms | 339 ms | 12.7% |
| Booking SQLite, `--scenario default --control always` | 639 ms | 327 ms | 48.9% |
| Booking PostgreSQL, both scenarios | 595 ms | 505 ms | 15.2% |
| Python Orders | 238 ms | 183 ms | 23.0% |

The control case still starts three app processes on three fresh forks. When setup permits, the control starts alongside the base and branch.

### Servers that wait for idle connections

The synthetic Node server in `e2e/testdata/keepalive` waits for the client to close idle HTTP sockets on shutdown. Earlier builds left the socket open until after stopping the app. They waited about 10 seconds and then killed the process. Closing idle connections first lets the server finish its shutdown handler.

Using the original issue baseline `09ccc23` and the combined build, a full check fell from **10,252 ms to 183 ms** (55.9×, five of five pairs). This speedup applies to servers that encountered the shutdown timeout. The timed configuration logs shutdown without changing the database so the benchmark can enforce identical coverage. The separate `TestGracefulShutdownClosesKeepAlive` test uses the default configuration and checks the database writes made on exit by both the seed and run processes.

With the binaries from [Reproduce the comparisons](#reproduce-the-comparisons), run the following from the repository root.

```sh
python scripts/bench-full-check.py "$work/before" "$work/after" \
  --before-project e2e/testdata/keepalive --after-project e2e/testdata/keepalive \
  --config doppel.bench.json --iterations 5
```

## Node compile cache

doppel's [Node compile cache](config.md#the-node-compile-cache) lets fresh Node processes reuse compiled code instead of parsing and compiling it again. These measurements compare `69390ec` with the commit that added the cache. They were run on the same host with Node.js 26.15.1 unless noted, Go 1.26 and SQLite. The first four rows use `scripts/bench-full-check.py --iterations 7`, which gives seven measured pairs in alternating order after one warmup pair. The script verifies identical calls, coverage and output on both sides. The Booking rows run both scenarios.

| Workload | Before | After | Pairs won | Change |
| --- | ---: | ---: | ---: | ---: |
| Booking, as shipped | 352 ms (332–366) | 346 ms (337–398) | 4/7 | −1.9% |
| Booking, cache line removed from `src/prepared.cjs` | 379 ms (368–398) | 341 ms (339–355) | 7/7 | −10.2% |
| Booking, `--require ./src/prepared.cjs` removed | 430 ms (424–441) | 348 ms (333–367) | 7/7 | −19.3% |
| Express app with public SDKs | 370 ms (360–386) | 329 ms (324–356) | 7/7 | −11.1% |
| The same app on Node.js 22.24 | 389 ms (377–409) | 368 ms (346–381) | 7/7 | −5.4% |
| Ghost 6.77 `browse`, Node.js 22.24 | 3,213 ms (3,139–3,486) | 2,954 ms (2,904–3,133) | 7/7 | −8.0% |

Shipped Booking already enables a compile cache in its own loader. Without that loader, the engine cache gives the same result, 348 ms. The Express app uses Express 4.21.2, `@aws-sdk/client-s3` 3.700.0, Stripe 17.4.0, Zod 3.23.8 and undici 6.21.0, with the Stripe and S3 fakes. It loads all of them at startup, and each warm cache cut its app start from about 207 ms to 174 ms. Outside doppel the same server reaches `listen` in 148 ms without a cache and 119 ms with a warm one. Most of the remaining time is module resolution and module bodies running. Ghost's app start went from 1,788 ms to 1,552 ms. Teardown stayed about the same, because writing entries that are already stored costs almost nothing. The Ghost row was measured with a separate pair runner that takes the benchmark lock before each timed check, because a whole `bench-full-check.py` run including two Ghost snapshots takes too long to hold the lock.

A check that starts with an empty cache compiles every module, then writes its entries before the app stops. Pass `--cold-node-cache` to empty both stores' caches before every check. In a check, only the first run for each checkout and scenario writes entries, so when base and branch share a checkout only one of them pays. The table compares the build before the cache, the first version of the cache, which wrote entries from every run, and the current one. Each row has seven measured pairs. The Ghost rows use the pair runner.

| Workload, empty cache | No cache | First version | Current | Current vs no cache | Current vs first version |
| --- | ---: | ---: | ---: | ---: | ---: |
| Booking, as shipped | 346 ms (328–372) | 391 ms (377–400) | 341 ms (333–353) | −1.5%, 4/7 | −12.6%, 7/7 |
| Express app with public SDKs | 350 ms (341–367) | 422 ms (406–448) | 395 ms (384–415) | +12.7%, 0/7 | −8.8%, 7/7 |
| Ghost 6.77 `browse`, Node.js 22.24 | 3,157 ms (3,128–3,176) | 3,822 ms (3,782–3,850) | 3,821 ms (3,795–3,844) | +21.0%, 0/7 | 0.0%, 2/7 |

The current build ran in both comparisons, so it has two medians: 341 and 342 ms for Booking, 395 and 385 ms for the Express app, and 3,821 and 3,824 ms for Ghost. Booking with an empty cache costs nothing extra, because its loader keeps its own cache in `.providers/cache`, which `--cold-node-cache` doesn't empty. doppel now leaves that cache in place instead of replacing it with its own. In the Express app and Ghost, the extra time is compiling with V8's code cache turned on and writing one file per module. For Ghost that is about 4,000 files and 28 MiB. Writing them took about 0.5 s of teardown on ext4. The other run's app, stopping at the same moment, took about 0.57 s to exit instead of about 0.07 s. With the cache on tmpfs, both teardowns took about 0.2 s. Creating, writing and renaming 4,000 small files took 324 ms on this ext4 disk and 90 ms on tmpfs. Halving the number of runs that write gains nothing for Ghost, because the files written by one run still slow down the other.

With a warm cache, the current build matches the first version: 343 ms against 352 ms for Booking (4/7), and 331 ms against 326 ms for the Express app (3/7). Against the build before the cache, Booking went from 341 to 340 ms (3/7) and the Express app from 352 to 329 ms (6/7). Ghost went from 3,172 ms (3,144–3,190) to 2,956 ms (2,926–2,965), winning 7 of 7 pairs.

A snapshot writes the entries for the code it runs, so the first check after `doppel snapshot` is usually already warm. In a fresh store, Ghost's first check after a snapshot took 2,978 ms instead of 3,198 ms in three of three pairs. Its snapshot took 35.3 s instead of 33.6 s. The Express app's first check took 328 ms instead of 356 ms in seven of seven pairs. Booking's took 335 ms (326–343) instead of 342 ms (330–359), winning 4 of 7 pairs. Its snapshot took 849 ms instead of 827 ms. Booking's providers load on the first business request, which the snapshot doesn't send. On disk the caches took 1.4 MiB for Booking, 3 MiB for the Express app and 21–28 MiB for Ghost.

```sh
python scripts/bench-full-check.py "$work/before" "$work/after" \
  --before-project examples/booking --after-project examples/booking --iterations 7
python scripts/bench-full-check.py "$work/before" "$work/after" \
  --before-project examples/booking --after-project examples/booking --iterations 7 --cold-node-cache
DOPPEL_NODE_COMPILE_CACHE=0 python scripts/bench-full-check.py "$work/before" "$work/after" \
  --before-project examples/booking --after-project examples/booking
```

The last command compares builds without the cache. That gave medians within noise: −2.6% for Booking (5/7 pairs) and −3.7% for the Express app (4/7).
