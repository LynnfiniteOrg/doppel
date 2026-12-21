# Linux pull request timings before and after #23

**Median wait for a PR verdict fell from 3m 53s to 1m 26s** across six
historical runs. Developers saved 2m 27s (63%) per run at the median,
including queue time. Median total runner use fell from 17m 45s to
16m 02s (10%) even though Linux jobs increased from six to seventeen.

[PR #23](https://github.com/LynnfiniteOrg/doppel/pull/23) split the package
tests across three jobs and the end-to-end (e2e) tests across fourteen.
The longest offline step fell from a median of 175.6s to 42.3s. The slowest
job differed across the three newer runs, so there is no consistent late
shard in this sample. Track wait for the verdict first when tuning the split.
More parallel jobs can queue when runners are busy.

## What happens when a job fails or skips

The timing sample only includes successful runs. To check failure handling
separately, [the verdict tests](../scripts/test_ci_paths.py) use the real
path selector and run the Python step from [`pr-check`](../.github/workflows/ci.yml)
with simulated job results. Reproduce locally with
`python -m unittest discover -s scripts -p 'test_ci_paths.py' -v`.

| Change | Simulated outcome | Observed verdict |
| --- | --- | --- |
| `README.md` only | All four test jobs skipped as planned | Pass (exit 0) |
| `README.md` only | Linux ran unexpectedly and succeeded | Fail (exit 1) |
| `go.mod` | Linux succeeded, other jobs skipped as planned | Pass (exit 0) |
| `go.mod` | Required Linux job failed, skipped or was cancelled | Fail (exit 1) for each case |
| `README.md` only | Planning failed, skipped or was cancelled | Fail (exit 1) for each case |

A failed Linux result produced `test-linux: failure (expected success)`.
These are local verdicts using the combined Linux result. No live pull
request was made to fail.

The [PR Linux jobs](../.github/workflows/ci.yml) and [nightly Linux sweep](../.github/workflows/nightly.yml)
both require PostgreSQL and run discovery and tests with only loopback
networking and `GOPROXY=off`. The nightly sweep sets `DOPPEL_ALL_BACKENDS=1`
for [SQLite and PostgreSQL](../e2e/helpers_test.go). A manual CI run can
enable the same setting with `all_backends` even though it skips PR planning.
These settings were checked in the workflows without dispatching new runs.

## How to repeat the comparison

Run [ci_timings.py](../scripts/ci_timings.py) with Python 3.11+ and an
authenticated GitHub CLI with read access to Actions. It prints the tables
below using existing run metadata and log archives. It cannot recover expired
logs. Replace the IDs with other comparable PR runs to measure a later change.

```sh
python scripts/ci_timings.py \
  --before 50289365701 50292695583 50560817344 \
  --after 50663912365 50665584805 50674898437
```

The baseline uses PRs #18, #19 and [#20](https://github.com/LynnfiniteOrg/doppel/pull/20),
the three successful Linux-only runs with the six-job split. The comparison
uses the first three successful Linux-only runs with the new split, starting
with #23. The next two were PR checks on revisions of the nightly workflow.
**Nightly runs are excluded** because they exercise different platforms,
backends and job counts. The script also rejects manual runs, retries, mixed
runner types and runs with other active platform jobs.

All six runs used standard GitHub-hosted Ubuntu runners and assigned 151
top-level e2e tests. The newer runs also overlapped dependency setup,
skipped building the CLI during discovery and used RAM-backed temporary
storage (`/dev/shm`) instead of runner temp storage. These measurements
cover the combined changes. Cache state, runner load and differences between
commits can affect a sample this small.

## Reading the tables

- **Wait** runs from workflow creation through completion of the required
  `pr-check`, including queues. This starts earlier than the first log line
  in `plan` used in the original PR comparison.
- **Linux tests** sums the full Linux job durations, including setup and
  cleanup. **Runner total** adds `plan` and `pr-check`. Each job contributes
  its own start-to-finish seconds even when jobs overlap. This measures usage
  before billing adjustments. The slowest job has the longest duration.
- **Setup** runs from job start to the offline command. **Offline** spans
  that command through the start of the slow-test report. Job timestamps
  have whole-second precision. Log intervals are rounded to tenths.
- **Discovery** includes network isolation and listing tests up to the e2e
  assignment message. **Execution** covers the rest of the offline step,
  including building and running tests. **Go e2e** is the package time Go
  reports within execution. Package jobs emit no discovery boundary, so
  their offline time combines listing and testing. A dash means unavailable.

## Results

Linux runner: `ubuntu-24.04`. All durations are in seconds.

| Group | Runs | Median wait | Median runner total | Median slowest job |
| --- | ---: | ---: | ---: | ---: |
| Before | 3 | 233 | 1065 | 213 |
| After | 3 | 86 | 962 | 68 |

| Group | PR run | Head commit | pr-check finished (UTC) | Wait | Linux tests | Runner total | Slowest Linux job |
| --- | --- | --- | --- | ---: | ---: | ---: | --- |
| Before | [50289365701](https://github.com/LynnfiniteOrg/doppel/actions/runs/50289365701) | [`dda8bfc0`](https://github.com/LynnfiniteOrg/doppel/commit/dda8bfc07a206057c34c419f6958da352da82750) | 2026-12-18T11:54:44Z | 233 | 1055 | 1065 | e2e-1 (213) |
| Before | [50292695583](https://github.com/LynnfiniteOrg/doppel/actions/runs/50292695583) | [`e703deca`](https://github.com/LynnfiniteOrg/doppel/commit/e703deca87ed53e2d89dfbc61b7b66aa57c42ac3) | 2026-12-18T12:16:23Z | 252 | 1104 | 1113 | e2e-1 (232) |
| Before | [50560817344](https://github.com/LynnfiniteOrg/doppel/actions/runs/50560817344) | [`3931e63b`](https://github.com/LynnfiniteOrg/doppel/commit/3931e63bdb438150d7bd0970a981ca2c53add297) | 2026-12-20T00:46:30Z | 223 | 947 | 960 | e2e-2 (200) |
| After | [50663912365](https://github.com/LynnfiniteOrg/doppel/actions/runs/50663912365) | [`e0839fa1`](https://github.com/LynnfiniteOrg/doppel/commit/e0839fa1b21fa499c3c6ff50b911bb0ca6e4b93f) | 2026-12-20T18:35:49Z | 85 | 966 | 976 | e2e-4 (68) |
| After | [50665584805](https://github.com/LynnfiniteOrg/doppel/actions/runs/50665584805) | [`4e802e61`](https://github.com/LynnfiniteOrg/doppel/commit/4e802e6172c2c5a8a8f9717f02f9d452215d4f69) | 2026-12-20T18:51:47Z | 90 | 954 | 962 | e2e-2 (73) |
| After | [50674898437](https://github.com/LynnfiniteOrg/doppel/actions/runs/50674898437) | [`f23e958c`](https://github.com/LynnfiniteOrg/doppel/commit/f23e958cc25bdeffdeb045d1251bcd46fa938129) | 2026-12-20T20:19:41Z | 86 | 947 | 956 | e2e-5 (66) |

### Run 50289365701

| Shard | Job | Setup | Offline | Discovery | Execution | Go e2e |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| packages | 138 | 31.6 | 102.2 | — | — | — |
| e2e-1 | 213 | 32.4 | 175.6 | 15.2 | 160.4 | 159.7 |
| e2e-2 | 151 | 27.0 | 120.2 | 12.3 | 107.9 | 107.1 |
| e2e-3 | 197 | 33.5 | 160.3 | 16.7 | 143.6 | 142.8 |
| e2e-4 | 168 | 38.7 | 124.3 | 14.0 | 110.3 | 109.5 |
| e2e-5 | 188 | 26.2 | 158.4 | 13.1 | 145.3 | 144.6 |

### Run 50292695583

| Shard | Job | Setup | Offline | Discovery | Execution | Go e2e |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| packages | 138 | 35.1 | 98.1 | — | — | — |
| e2e-1 | 232 | 33.5 | 194.6 | 18.1 | 176.5 | 175.6 |
| e2e-2 | 169 | 31.7 | 133.3 | 13.2 | 120.1 | 119.3 |
| e2e-3 | 181 | 29.5 | 147.3 | 14.7 | 132.6 | 131.9 |
| e2e-4 | 179 | 35.4 | 138.7 | 18.7 | 120.0 | 119.2 |
| e2e-5 | 205 | 27.2 | 173.6 | 15.7 | 157.8 | 157.1 |

### Run 50560817344

| Shard | Job | Setup | Offline | Discovery | Execution | Go e2e |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| packages | 124 | 28.8 | 90.1 | — | — | — |
| e2e-1 | 189 | 31.1 | 153.7 | 14.4 | 139.3 | 138.6 |
| e2e-2 | 200 | 28.7 | 168.2 | 17.5 | 150.6 | 149.7 |
| e2e-3 | 156 | 25.6 | 127.3 | 12.5 | 114.8 | 114.1 |
| e2e-4 | 117 | 23.9 | 90.9 | 11.1 | 79.9 | 79.3 |
| e2e-5 | 161 | 24.5 | 132.4 | 11.3 | 121.1 | 120.5 |

### Run 50663912365

| Shard | Job | Setup | Offline | Discovery | Execution | Go e2e |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| packages-1 | 57 | 19.6 | 34.2 | — | — | — |
| packages-2 | 51 | 20.4 | 28.2 | — | — | — |
| packages-3 | 50 | 20.2 | 25.7 | — | — | — |
| e2e-1 | 59 | 23.4 | 32.1 | 8.5 | 23.6 | 22.9 |
| e2e-2 | 55 | 18.8 | 33.9 | 6.4 | 27.4 | 26.8 |
| e2e-3 | 57 | 17.4 | 38.0 | 7.2 | 30.8 | 30.2 |
| e2e-4 | 68 | 22.6 | 42.3 | 8.5 | 33.8 | 33.0 |
| e2e-5 | 51 | 16.2 | 32.3 | 6.2 | 26.1 | 25.4 |
| e2e-6 | 56 | 29.5 | 22.6 | 5.2 | 17.4 | 16.9 |
| e2e-7 | 63 | 19.1 | 42.0 | 8.3 | 33.7 | 33.0 |
| e2e-8 | 58 | 25.3 | 31.2 | 5.5 | 25.7 | 25.2 |
| e2e-9 | 53 | 18.6 | 32.2 | 6.3 | 25.9 | 25.3 |
| e2e-10 | 58 | 21.3 | 33.1 | 6.6 | 26.5 | 25.9 |
| e2e-11 | 61 | 18.3 | 40.7 | 7.6 | 33.1 | 32.4 |
| e2e-12 | 56 | 18.9 | 35.5 | 8.2 | 27.4 | 26.7 |
| e2e-13 | 59 | 25.2 | 30.7 | 6.5 | 24.2 | 23.6 |
| e2e-14 | 54 | 25.1 | 26.2 | 5.5 | 20.7 | 20.2 |

### Run 50665584805

| Shard | Job | Setup | Offline | Discovery | Execution | Go e2e |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| packages-1 | 56 | 24.9 | 27.4 | — | — | — |
| packages-2 | 49 | 25.8 | 19.6 | — | — | — |
| packages-3 | 40 | 19.5 | 19.0 | — | — | — |
| e2e-1 | 42 | 17.6 | 22.2 | 5.5 | 16.7 | 16.2 |
| e2e-2 | 73 | 20.5 | 50.0 | 9.2 | 40.8 | 40.0 |
| e2e-3 | 66 | 21.0 | 41.2 | 8.8 | 32.4 | 31.6 |
| e2e-4 | 57 | 27.7 | 26.4 | 5.3 | 21.1 | 20.6 |
| e2e-5 | 60 | 21.7 | 35.0 | 6.8 | 28.2 | 27.5 |
| e2e-6 | 39 | 13.7 | 22.9 | 5.0 | 17.9 | 17.4 |
| e2e-7 | 60 | 18.6 | 38.6 | 7.6 | 31.0 | 30.4 |
| e2e-8 | 69 | 21.9 | 44.3 | 8.3 | 36.0 | 35.3 |
| e2e-9 | 69 | 23.8 | 42.1 | 8.4 | 33.7 | 32.9 |
| e2e-10 | 70 | 24.4 | 41.9 | 8.4 | 33.5 | 32.8 |
| e2e-11 | 56 | 18.8 | 34.6 | 6.4 | 28.2 | 27.6 |
| e2e-12 | 56 | 19.1 | 34.5 | 8.3 | 26.2 | 25.5 |
| e2e-13 | 48 | 16.6 | 28.4 | 6.2 | 22.2 | 21.6 |
| e2e-14 | 44 | 17.2 | 24.1 | 5.3 | 18.8 | 18.3 |

### Run 50674898437

| Shard | Job | Setup | Offline | Discovery | Execution | Go e2e |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| packages-1 | 57 | 17.8 | 36.4 | — | — | — |
| packages-2 | 42 | 18.4 | 21.1 | — | — | — |
| packages-3 | 49 | 27.4 | 19.7 | — | — | — |
| e2e-1 | 44 | 20.6 | 22.0 | 5.3 | 16.7 | 16.3 |
| e2e-2 | 55 | 24.3 | 28.3 | 5.2 | 23.0 | 22.6 |
| e2e-3 | 56 | 19.7 | 33.7 | 6.8 | 26.9 | 26.3 |
| e2e-4 | 64 | 24.1 | 37.1 | 7.5 | 29.6 | 28.9 |
| e2e-5 | 66 | 20.2 | 42.2 | 7.5 | 34.7 | 34.0 |
| e2e-6 | 64 | 25.1 | 35.6 | 8.8 | 26.8 | 26.1 |
| e2e-7 | 53 | 20.4 | 29.5 | 5.7 | 23.8 | 23.3 |
| e2e-8 | 61 | 19.1 | 39.7 | 8.0 | 31.7 | 31.1 |
| e2e-9 | 62 | 22.0 | 36.1 | 7.2 | 28.9 | 28.3 |
| e2e-10 | 48 | 17.1 | 28.7 | 5.9 | 22.8 | 22.2 |
| e2e-11 | 65 | 20.7 | 41.0 | 7.7 | 33.3 | 32.6 |
| e2e-12 | 61 | 23.3 | 35.1 | 8.7 | 26.4 | 25.8 |
| e2e-13 | 50 | 16.6 | 30.5 | 6.6 | 23.9 | 23.2 |
| e2e-14 | 50 | 21.8 | 26.2 | 5.7 | 20.5 | 20.0 |
